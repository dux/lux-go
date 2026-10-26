package lux

import (
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Record is embedded by every model, so every object has a ref.
type Record struct {
	Ref        string    `db:"ref"`
	CreatedAt  time.Time `db:"created_at"`
	UpdatedAt  time.Time `db:"updated_at"`
	CreatorRef string    `db:"creator_ref"`

	epoch uint64 // cache token taken before this object was read; see cache.Epoch
}

func (r *Record) record() *Record { return r }

// Model is a struct that embeds lux.Record, exports itself and has a policy.
type Model interface {
	record() *Record
	Export(e *Export)
	Can(c *Ctx, a Action) error
}

// Validator is optional; Create and Update run it after the tag validation.
type Validator interface {
	Validate(c *Ctx) error
}

type schema struct {
	name, table string
	typ         reflect.Type
	fields      []field // Record fields first
	byColumn    map[string]*field
	columns     string // quoted, comma separated, in field order
}

type field struct {
	name     string // Go field name
	column   string
	index    []int
	goType   reflect.Type
	sqlType  string
	notNull  bool
	def      string // SQL default for NOT NULL columns
	record   bool
	required bool
	unique   bool
	indexed  bool
	email    bool
	readonly bool
	min, max *int
	doc      string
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

// Register adds model T, stored in table, named name in the API. It generates name/show,
// create, update and delete, plus name/list when the model has a Scope method.
//
//	lux.Register[Project](app, "project", "projects")
func Register[T any, PT interface {
	*T
	Model
}](app *App, name, table string, opts ...RegisterOption) {
	app.mustNotStart()
	if !modelName.MatchString(name) {
		panic(fmt.Sprintf("lux: model name %q must match %s", name, modelName))
	}
	if _, dup := app.byName[name]; dup {
		panic(fmt.Sprintf("lux: model %q already registered", name))
	}
	for _, s := range app.models {
		if s.table == table {
			panic(fmt.Sprintf("lux: table %q already registered for model %q", table, s.name))
		}
	}
	typ := reflect.TypeFor[T]()
	if _, dup := app.byType[typ]; dup {
		panic(fmt.Sprintf("lux: type %s already registered", typ.Name()))
	}
	var o registerOptions
	for _, opt := range opts {
		opt(&o)
	}
	s := buildSchema(typ, name, table)
	app.models = append(app.models, s)
	app.byName[name] = s
	app.byType[typ] = s
	registerCRUD(app, s, o)
}

func buildSchema(typ reflect.Type, name, table string) *schema {
	s := &schema{name: name, table: table, typ: typ, byColumn: map[string]*field{}}
	recordType := reflect.TypeFor[Record]()
	var own []field
	for i := range typ.NumField() {
		sf := typ.Field(i)
		if sf.Anonymous && sf.Type == recordType {
			for j := range recordType.NumField() {
				rf := recordType.Field(j)
				if !rf.IsExported() {
					continue
				}
				f := newField(typ.Name(), rf, []int{i, j})
				f.record = true
				s.fields = append(s.fields, f)
			}
			continue
		}
		if !sf.IsExported() {
			continue
		}
		tag := sf.Tag.Get("db")
		if tag == "-" {
			continue
		}
		if tag == "" {
			panic(fmt.Sprintf("lux: %s.%s needs a db tag", typ.Name(), sf.Name))
		}
		own = append(own, newField(typ.Name(), sf, []int{i}))
	}
	s.fields = append(s.fields, own...)
	cols := make([]string, len(s.fields))
	for i := range s.fields {
		f := &s.fields[i]
		if _, dup := s.byColumn[f.column]; dup {
			panic(fmt.Sprintf("lux: %s.%s: column %q used twice", typ.Name(), f.name, f.column))
		}
		s.byColumn[f.column] = f
		cols[i] = pgx.Identifier{f.column}.Sanitize()
	}
	s.columns = strings.Join(cols, ", ")
	return s
}

var sqlTypes = map[reflect.Type][2]string{ // Go type -> SQL type, NOT NULL default
	reflect.TypeFor[string]():         {"text", "''"},
	reflect.TypeFor[int]():            {"bigint", "0"},
	reflect.TypeFor[int64]():          {"bigint", "0"},
	reflect.TypeFor[int32]():          {"integer", "0"},
	reflect.TypeFor[float64]():        {"double precision", "0"},
	reflect.TypeFor[bool]():           {"boolean", "false"},
	reflect.TypeFor[time.Time]():      {"timestamptz", "now()"},
	reflect.TypeFor[[]string]():       {"text[]", "'{}'"},
	reflect.TypeFor[map[string]any](): {"jsonb", "'{}'"},
}

func newField(model string, sf reflect.StructField, index []int) field {
	f := field{name: sf.Name, column: sf.Tag.Get("db"), index: index, goType: sf.Type, doc: sf.Tag.Get("doc")}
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
	f.sqlType = sql[0]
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

// utcTimes converts scanned times to UTC; pgx decodes timestamptz in the local zone.
func (s *schema) utcTimes(obj Model) {
	v := reflect.ValueOf(obj).Elem()
	for i := range s.fields {
		f := v.FieldByIndex(s.fields[i].index)
		if f.Kind() == reflect.Pointer {
			if f.IsNil() {
				continue
			}
			f = f.Elem()
		}
		if t, ok := f.Addr().Interface().(*time.Time); ok {
			*t = t.UTC()
		}
	}
}

// value is the field's value as a query argument; nil slices and maps of NOT NULL columns
// become empty, since pgx sends them as NULL.
func (f *field) value(obj Model) any {
	v := reflect.ValueOf(obj).Elem().FieldByIndex(f.index)
	if f.notNull && (v.Kind() == reflect.Slice || v.Kind() == reflect.Map) && v.IsNil() {
		if v.Kind() == reflect.Slice {
			return reflect.MakeSlice(v.Type(), 0, 0).Interface()
		}
		return reflect.MakeMap(v.Type()).Interface()
	}
	return v.Interface()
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
