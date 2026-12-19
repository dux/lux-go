package lux

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	bunschema "github.com/uptrace/bun/schema"
)

// Record is embedded by every model, so every object has a ref. Columns are Bun's: the model
// names its table with bun.BaseModel and its columns with bun tags.
//
//	type Todo struct {
//		bun.BaseModel `bun:"table:todos"`
//		lux.Record
//		Title string   `bun:"title" lux:"required,max=200"`
//		Tags  []string `bun:"tags,array"`
//	}
type Record struct {
	Ref        string    `bun:"ref,pk"`
	CreatedAt  time.Time `bun:"created_at"`
	UpdatedAt  time.Time `bun:"updated_at"`
	CreatorRef string    `bun:"creator_ref"`
	UpdaterRef string    `bun:"updater_ref"`

	epoch  uint64  // cache token taken before this object was read; see cache.Epoch
	saving *saving // the Create or Update in progress; see Changed
}

func (r *Record) record() *Record { return r }

// AfterScanRow is Bun's per-row hook: it stamps the cache token lux took before the query, so
// an export built from a row read before a concurrent update is never cached.
func (r *Record) AfterScanRow(ctx context.Context) error {
	if epoch, ok := ctx.Value(epochKey{}).(uint64); ok {
		r.epoch = epoch
	}
	return nil
}

// Model is a struct that embeds lux.Record and has a policy. The struct is the row: it stays on
// the server. It exports itself as a Shaper (Short and Full, built on every call) or as an
// Exporter (Export, cached per object); Register refuses a model that is neither.
type Model interface {
	record() *Record
	Can(c *Ctx, a Action) error
}

// Validator is optional; Create and Update run it after the tag validation.
type Validator interface {
	Validate(c *Ctx) error
}

// Index is a composite (or single column) index a model asks for with an Indexes method.
// Migrate names it <table>_<col1>_<col2>_key when Unique, else <table>_<col1>_<col2>_idx.
type Index struct {
	Columns []string
	Unique  bool
}

// Indexer is optional: the indexes a model needs besides its lux:"unique" and lux:"index" tags.
//
//	func (*Member) Indexes() []lux.Index {
//		return []lux.Index{{Columns: []string{"user_ref", "realm_ref"}, Unique: true}}
//	}
type Indexer interface {
	Indexes() []Index
}

type schema struct {
	name, table string
	typ         reflect.Type
	fields      []field // in Bun's order: ref first
	byColumn    map[string]*field
	indexes     []Index                                               // from Indexer
	uniques     map[string]string                                     // unique index name -> the column a violation is reported on
	load        func(c *Ctx, refs []string) (map[string]Model, error) // Load[T], for the include map
}

type field struct {
	name         string // Go field name
	column       string
	index        []int
	goType       reflect.Type
	sqlType      string
	explicitType bool // sqlType from bun:",type:..."
	notNull      bool
	def          string // SQL default for NOT NULL columns
	record       bool
	required     bool
	unique       bool
	indexed      bool
	email        bool
	readonly     bool
	immutable    bool
	min, max     *int
	doc          string
}

var modelName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// RegisterOption changes what Register generates.
type RegisterOption func(*registerOptions)

type registerOptions struct {
	only map[string]bool // nil = every generated action
}

var crudVerbs = []string{"show", "create", "update", "delete", "list"}

// Only limits the generated actions to the named ones: show, create, update, delete, list.
//
//	lux.Register[User](app, "user", "users", lux.Only("show", "update"))
func Only(actions ...string) RegisterOption {
	for _, a := range actions {
		if !contains(crudVerbs, a) {
			panic(fmt.Sprintf("lux: Only: unknown action %q (actions: %s)", a, strings.Join(crudVerbs, ", ")))
		}
	}
	return func(o *registerOptions) {
		o.only = map[string]bool{}
		for _, a := range actions {
			o.only[a] = true
		}
	}
}

// Register adds model T, named name in the API; its table is Bun's (bun.BaseModel tag). It
// generates name/show, create, update and delete, plus name/list when the model has a Scope
// method.
//
//	lux.Register[Project](app, "project")
func Register[T any, PT interface {
	*T
	Model
}](app *App, name string, opts ...RegisterOption) {
	app.mustNotStart()
	if !modelName.MatchString(name) {
		panic(fmt.Sprintf("lux: model name %q must match %s", name, modelName))
	}
	if _, dup := app.byName[name]; dup {
		panic(fmt.Sprintf("lux: model %q already registered", name))
	}
	typ := reflect.TypeFor[T]()
	if _, dup := app.byType[typ]; dup {
		panic(fmt.Sprintf("lux: type %s already registered", typ.Name()))
	}
	s := buildSchema(app.db.Table(typ), name)
	for _, other := range app.models {
		if other.table == s.table {
			panic(fmt.Sprintf("lux: table %q already registered for model %q", s.table, other.name))
		}
	}
	var o registerOptions
	for _, opt := range opts {
		opt(&o)
	}
	app.models = append(app.models, s)
	app.byName[name] = s
	app.byType[typ] = s
	if _, ok := s.newObject().(Exporter); !ok {
		if _, ok := s.newObject().(Shaper); !ok {
			panic(fmt.Sprintf("lux: %s needs Short and Full (lux.Shaper) or Export and ShortKeys (lux.Exporter)", typ.Name()))
		}
	}
	s.load = func(c *Ctx, refs []string) (map[string]Model, error) {
		objs, err := Load[T, PT](c, refs)
		out := make(map[string]Model, len(objs))
		for ref, obj := range objs {
			out[ref] = obj
		}
		return out, err
	}
	registerCRUD(app, s, o)
}

func buildSchema(t *bunschema.Table, name string) *schema {
	typ := t.Type
	s := &schema{name: name, table: t.Name, typ: typ, byColumn: map[string]*field{}, uniques: map[string]string{t.Name + "_pkey": "ref"}}
	recordAt := -1
	for i := range typ.NumField() {
		if sf := typ.Field(i); sf.Anonymous && sf.Type == reflect.TypeFor[Record]() {
			recordAt = i
		}
	}
	if recordAt < 0 {
		panic(fmt.Sprintf("lux: %s must embed lux.Record", typ.Name()))
	}
	for _, bf := range t.Fields {
		f := newField(typ.Name(), bf)
		f.record = len(bf.Index) > 1 && bf.Index[0] == recordAt
		// lux owns the Record: ref, created_at and creator_ref never change, the update stamps it sets
		f.immutable = f.immutable || f.record && f.column != "updated_at" && f.column != "updater_ref"
		s.fields = append(s.fields, f)
	}
	for i := range s.fields {
		f := &s.fields[i]
		s.byColumn[f.column] = f
		if f.unique {
			s.uniques[Index{Columns: []string{f.column}, Unique: true}.name(s.table)] = f.column
		}
	}
	if ix, ok := reflect.New(typ).Interface().(Indexer); ok {
		s.indexes = ix.Indexes()
	}
	for _, ix := range s.indexes {
		if len(ix.Columns) == 0 {
			panic(fmt.Sprintf("lux: %s.Indexes: an index needs columns", typ.Name()))
		}
		for _, col := range ix.Columns {
			if _, ok := s.byColumn[col]; !ok {
				panic(fmt.Sprintf("lux: %s.Indexes: no column %q", typ.Name(), col))
			}
		}
		if ix.Unique {
			// a violation is reported on the last column: providers(realm_ref, name) -> name
			s.uniques[ix.name(s.table)] = ix.Columns[len(ix.Columns)-1]
		}
	}
	return s
}

// name is the index's name on table: <table>_<col1>_<col2>_key when unique, else _idx, cut to
// the 63 bytes Postgres keeps of a name, so a violation's constraint name matches it.
func (ix Index) name(table string) string {
	suffix := "_idx"
	if ix.Unique {
		suffix = "_key"
	}
	name := table + "_" + strings.Join(ix.Columns, "_") + suffix
	if len(name) <= maxIdent {
		return name
	}
	n := maxIdent
	for !utf8.RuneStart(name[n]) {
		n-- // Postgres does not split a character
	}
	return name[:n]
}

// maxIdent is the length in bytes Postgres cuts identifiers to.
const maxIdent = 63

var sqlTypes = map[reflect.Type][2]string{ // Go type -> SQL type, NOT NULL default
	reflect.TypeFor[string]():           {"text", "''"},
	reflect.TypeFor[int]():              {"bigint", "0"},
	reflect.TypeFor[int64]():            {"bigint", "0"},
	reflect.TypeFor[int32]():            {"integer", "0"},
	reflect.TypeFor[float64]():          {"double precision", "0"},
	reflect.TypeFor[bool]():             {"boolean", "false"},
	reflect.TypeFor[time.Time]():        {"timestamptz", "now()"},
	reflect.TypeFor[Date]():             {"date", "CURRENT_DATE"},
	reflect.TypeFor[[]Date]():           {"date[]", "'{}'"},
	reflect.TypeFor[[]string]():         {"text[]", "'{}'"},
	reflect.TypeFor[[]float64]():        {"double precision[]", "'{}'"},
	reflect.TypeFor[map[string]any]():   {"jsonb", "'{}'"},
	reflect.TypeFor[[]map[string]any](): {"jsonb", "'[]'"},
}

func newField(model string, bf *bunschema.Field) field {
	sf := bf.StructField
	f := field{name: bf.GoName, column: bf.Name, index: bf.Index, goType: sf.Type, doc: sf.Tag.Get("doc")}
	base := sf.Type
	if base.Kind() == reflect.Pointer {
		base = base.Elem()
	} else {
		f.notNull = true
	}
	sql, ok := sqlTypes[base]
	if !ok {
		panic(fmt.Sprintf("lux: %s.%s: unsupported type %s", model, sf.Name, sf.Type))
	}
	if sql[0] == "jsonb" && bf.Tag.HasOption("array") {
		panic(fmt.Sprintf("lux: %s.%s: a %s column is jsonb and takes no ,array", model, sf.Name, base))
	}
	if base.Kind() == reflect.Slice && sql[0] != "jsonb" && !bf.Tag.HasOption("array") {
		panic(fmt.Sprintf("lux: %s.%s: a %s column needs bun:\"%s,array\"", model, sf.Name, base, bf.Name))
	}
	f.sqlType = sql[0]
	// bun:",type:numeric": the column's own type, same Go type and default (bun fills
	// UserSQLType with its own guess when the tag has none, so read the tag)
	if typ, ok := bf.Tag.Option("type"); ok && typ != "" {
		f.sqlType = strings.ToLower(typ)
		f.explicitType = true
	}
	if f.notNull {
		f.def = sql[1]
	}
	if tag := sf.Tag.Get("lux"); tag != "" {
		for _, opt := range strings.Split(tag, ",") {
			key, val, hasVal := strings.Cut(strings.TrimSpace(opt), "=")
			switch {
			case key == "required" && !hasVal:
				f.required = true
			case key == "unique" && !hasVal:
				f.unique = true
			case key == "index" && !hasVal:
				f.indexed = true
			case key == "email" && !hasVal:
				f.email = true
			case key == "readonly" && !hasVal:
				f.readonly = true
			case key == "immutable" && !hasVal:
				f.immutable = true
			case (key == "min" || key == "max") && hasVal:
				n, err := strconv.Atoi(val)
				if err != nil {
					panic(fmt.Sprintf("lux: %s.%s: %s needs a number, got %q", model, sf.Name, key, val))
				}
				if key == "min" {
					f.min = &n
				} else {
					f.max = &n
				}
			default:
				panic(fmt.Sprintf("lux: %s.%s: unknown lux tag option %q", model, sf.Name, opt))
			}
		}
	}
	return f
}

// schemaOf returns the registered schema of T, panicking with the type name otherwise.
func schemaOf[T any](app *App) *schema {
	typ := reflect.TypeFor[T]()
	s, ok := app.byType[typ]
	if !ok {
		panic(fmt.Sprintf("lux: unregistered model %s", typ.Name()))
	}
	return s
}

func (a *App) schemaFor(obj Model) *schema {
	typ := reflect.TypeOf(obj).Elem()
	s, ok := a.byType[typ]
	if !ok {
		panic(fmt.Sprintf("lux: unregistered model %s", typ.Name()))
	}
	return s
}

// newObject is a zero *T of the schema's type.
func (s *schema) newObject() Model { return reflect.New(s.typ).Interface().(Model) }

// scanTargets points at every field of obj, in column order.
func (s *schema) scanTargets(obj Model) []any {
	v := reflect.ValueOf(obj).Elem()
	out := make([]any, len(s.fields))
	for i := range s.fields {
		out[i] = v.FieldByIndex(s.fields[i].index).Addr().Interface()
	}
	return out
}

// fillEmpty sets nil slices and maps of NOT NULL columns to empty ones, which Bun would write as
// NULL.
func (s *schema) fillEmpty(obj Model) {
	v := reflect.ValueOf(obj).Elem()
	for i := range s.fields {
		f := &s.fields[i]
		fv := v.FieldByIndex(f.index)
		if !f.notNull || (fv.Kind() != reflect.Slice && fv.Kind() != reflect.Map) || !fv.IsNil() {
			continue
		}
		if fv.Kind() == reflect.Slice {
			fv.Set(reflect.MakeSlice(fv.Type(), 0, 0))
		} else {
			fv.Set(reflect.MakeMap(fv.Type()))
		}
	}
}

// writable fields are the ones the generated create/update actions take.
func (s *schema) writable() []*field {
	var out []*field
	for i := range s.fields {
		if f := &s.fields[i]; !f.record && !f.readonly {
			out = append(out, f)
		}
	}
	return out
}
