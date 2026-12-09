package lux

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dux/lux-go/lux/cache"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/uptrace/bun"
)

var refPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const refAlphabet = "0123456789abcdefghijklmnopqrstuvwxyz"

// newRef is 16 random chars over refAlphabet, by rejection sampling so each char is uniform.
func newRef() string {
	const limit = 256 - 256%len(refAlphabet)
	out := make([]byte, 0, 16)
	buf := make([]byte, 32)
	for len(out) < 16 {
		_, _ = rand.Read(buf)
		for _, b := range buf {
			if int(b) < limit && len(out) < 16 {
				out = append(out, refAlphabet[int(b)%len(refAlphabet)])
			}
		}
	}
	return string(out)
}

// now matches what Postgres stores: UTC, microsecond precision.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// Find loads T by ref and checks the Read policy.
func Find[T any, PT interface {
	*T
	Model
}](c *Ctx, ref string) (PT, error) {
	return FindBy[T, PT](c, "ref", ref)
}

// FindBy loads the first T whose column equals value and checks the Read policy.
func FindBy[T any, PT interface {
	*T
	Model
}](c *Ctx, column string, value any) (PT, error) {
	s := schemaOf[T](c.App)
	if _, ok := s.byColumn[column]; !ok {
		panic(fmt.Sprintf("lux: %s has no column %q", s.name, column))
	}
	obj, err := loadOne(c.Context(), c.DB(), s, "? = ?", bun.Ident(column), value)
	if err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, NotFound(s.name + " not found")
	}
	if err := Authorize(c, obj, Read); err != nil {
		return nil, err
	}
	return obj.(PT), nil
}

// epochKey holds the cache token in a query's context.
type epochKey struct{}

// epochHook takes the cache token before every Bun query runs; Record.AfterScanRow stamps it on
// each scanned row. Outside production it also hands the scanned rows to the reads recorder of
// a lux.Cached build (see deps.go).
type epochHook struct {
	cache *cache.LRU
	reads bool
}

func (h epochHook) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return context.WithValue(ctx, epochKey{}, h.cache.Epoch())
}

func (h epochHook) AfterQuery(ctx context.Context, e *bun.QueryEvent) {
	if h.reads && e.Err == nil && e.Model != nil {
		recordRows(ctx, e.Model.Value())
	}
}

func typed[T any, PT interface {
	*T
	Model
}](objs []Model) []PT {
	out := make([]PT, len(objs))
	for i, obj := range objs {
		out[i] = obj.(PT)
	}
	return out
}

// selectModels loads the objects of s that apply selects (nil = all).
func selectModels(ctx context.Context, db bun.IDB, s *schema, apply func(*bun.SelectQuery) *bun.SelectQuery) ([]Model, error) {
	dest := reflect.New(reflect.SliceOf(reflect.PointerTo(s.typ)))
	q := db.NewSelect().Model(dest.Interface())
	if apply != nil {
		q = apply(q)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	list := dest.Elem()
	out := make([]Model, list.Len())
	for i := range out {
		out[i] = list.Index(i).Interface().(Model)
	}
	return out, nil
}

// loadOne is an unchecked load of the first row matching where (Bun placeholders); nil when no
// row matches.
func loadOne(ctx context.Context, db bun.IDB, s *schema, where string, args ...any) (Model, error) {
	objs, err := selectModels(ctx, db, s, func(q *bun.SelectQuery) *bun.SelectQuery {
		return q.Where(where, args...).Limit(1)
	})
	if err != nil || len(objs) == 0 {
		return nil, err
	}
	return objs[0], nil
}

var errNoRow = errors.New("lux: no row")

// cachedRow is an unchecked load by ref through the cache, outside any transaction; nil when no
// row matches. The cache keeps the column values, and every call decodes a fresh object the
// caller may change.
func (a *App) cachedRow(ctx context.Context, s *schema, ref string) (Model, error) {
	since := a.rows.Epoch()
	key, hit := rowKey(s.name, ref), true
	raw, err := a.rows.FetchSince(key, a.Config.Cache.TTL, since, func() ([]byte, error) {
		hit = false
		// shared by concurrent callers, so one canceled request does not fail the others
		obj, err := loadOne(fillCtx(context.WithoutCancel(ctx), "row"), a.db, s, "ref = ?", ref)
		if err != nil {
			return nil, err
		}
		if obj == nil {
			return nil, errNoRow
		}
		return s.encodeRow(obj)
	})
	recordCache(ctx, "row", key, hit)
	if errors.Is(err, errNoRow) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	obj, err := s.decodeRow(raw, ref, since)
	if err == nil {
		recordRead(ctx, obj) // a hit runs no query for epochHook to see
	}
	return obj, err
}

// encodeRow is obj's column values as a JSON array, in field order: how the row cache keeps it.
func (s *schema) encodeRow(obj Model) ([]byte, error) {
	v := reflect.ValueOf(obj).Elem()
	values := make([]any, len(s.fields))
	for i := range s.fields {
		values[i] = v.FieldByIndex(s.fields[i].index).Interface()
	}
	return json.Marshal(values)
}

// decodeRow is a fresh object from an encodeRow value, stamped with epoch.
func (s *schema) decodeRow(raw []byte, ref string, epoch uint64) (Model, error) {
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil || len(values) != len(s.fields) {
		return nil, fmt.Errorf("lux: cached %s row %s is corrupt", s.name, ref)
	}
	obj := s.newObject()
	for i, target := range s.scanTargets(obj) {
		if err := json.Unmarshal(values[i], target); err != nil {
			return nil, fmt.Errorf("lux: cached %s row %s: %s: %w", s.name, ref, s.fields[i].column, err)
		}
	}
	obj.record().epoch = epoch
	return obj, nil
}

// Load returns the T objects with refs, keyed by ref, through the row cache: cached rows are
// reused and the misses load in one query. No policy is checked: use it for objects the caller
// may already see through the object that nests them (a list's owner and members). Refs that
// match no row, and invalid refs, are absent; duplicates load once. Inside lux.Tx it queries the
// transaction and caches nothing.
func Load[T any, PT interface {
	*T
	Model
}](c *Ctx, refs []string) (map[string]PT, error) {
	s := schemaOf[T](c.App)
	store := c.App.rows
	since := store.Epoch()
	out := make(map[string]PT, len(refs))
	var misses []string
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if seen[ref] || !refPattern.MatchString(ref) {
			continue
		}
		seen[ref] = true
		if c.tx == nil {
			key := rowKey(s.name, ref)
			raw, ok := store.Get(key)
			recordCache(c.Context(), "row", key, ok)
			if ok {
				obj, err := s.decodeRow(raw, ref, since)
				if err != nil {
					return nil, err
				}
				recordRead(c.Context(), obj)
				out[ref] = obj.(PT)
				continue
			}
		}
		misses = append(misses, ref)
	}
	if len(misses) == 0 {
		return out, nil
	}
	objs, err := selectModels(fillCtx(c.Context(), "row"), c.DB(), s, func(q *bun.SelectQuery) *bun.SelectQuery {
		return q.Where("?TableAlias.ref IN (?)", bun.List(misses))
	})
	if err != nil {
		return nil, err
	}
	for _, obj := range objs {
		rec := obj.record()
		out[rec.Ref] = obj.(PT)
		if c.tx == nil {
			raw, err := s.encodeRow(obj)
			if err != nil {
				return nil, err
			}
			store.SetSince(rowKey(s.name, rec.Ref), raw, c.App.Config.Cache.TTL, rec.epoch)
		}
	}
	return out, nil
}

// Create inserts obj: a random ref, timestamps, the creator and the updater, then the Create
// policy. In one transaction (a savepoint inside lux.Tx) it then asks the FieldPolicy and runs
// BeforeSave, validation, the insert and AfterSave. Only a system context may preset the ref or
// the creator.
func (c *Ctx) Create(obj Model) error {
	s := c.App.schemaFor(obj)
	rec := obj.record()
	if rec.Ref == "" {
		rec.Ref = newRef()
	} else if !c.system {
		return forbiddenField("ref", "can't be set")
	} else if !refPattern.MatchString(rec.Ref) {
		return InvalidField("ref", "is invalid")
	}
	if rec.CreatorRef != "" && rec.CreatorRef != c.UserRef() && !c.system {
		return forbiddenField("creator_ref", "can't be set")
	}
	rec.CreatedAt = now()
	rec.UpdatedAt = rec.CreatedAt
	if rec.CreatorRef == "" {
		rec.CreatorRef = c.UserRef()
	}
	rec.UpdaterRef = c.UserRef()
	if err := Authorize(c, obj, Create); err != nil {
		return err
	}
	return c.save(s, obj, Create, time.Time{}, func(ctx context.Context, tx bun.Tx) (sql.Result, error) {
		return tx.NewInsert().Model(obj).Exec(ctx)
	})
}

// Update saves every non-Record column of obj, updated_at, and the updater unless c has no user,
// after the Update policy; like Create it asks the FieldPolicy and runs BeforeSave, validation
// and AfterSave in one transaction, and it refuses a change of a lux:"immutable" field or of
// ref, created_at and creator_ref. It invalidates obj's cache entries in every process. obj must
// be loaded: when the row's updated_at no longer matches obj's, someone else changed it and
// Update fails with a 409 conflict. On failure obj's Record is as before.
func (c *Ctx) Update(obj Model) error {
	s := c.App.schemaFor(obj)
	rec := obj.record()
	if err := Authorize(c, obj, Update); err != nil {
		return err
	}
	cols := []string{"updated_at"}
	if c.UserRef() != "" {
		cols = append(cols, "updater_ref")
	}
	for i := range s.fields {
		if f := &s.fields[i]; !f.record {
			cols = append(cols, f.column)
		}
	}
	saved := *rec
	rec.UpdatedAt = now()
	if c.UserRef() != "" {
		rec.UpdaterRef = c.UserRef()
	}
	err := c.save(s, obj, Update, saved.UpdatedAt, func(ctx context.Context, tx bun.Tx) (sql.Result, error) {
		return tx.NewUpdate().Model(obj).Column(cols...).WherePK().Where("updated_at = ?", saved.UpdatedAt).Exec(ctx)
	})
	if err != nil {
		*rec = saved
	}
	return err
}

// Delete removes obj after the Delete policy, runs BeforeDelete before and AfterDelete after the
// statement, in the same transaction, and invalidates its cache entries in every process.
func (c *Ctx) Delete(obj Model) error {
	s := c.App.schemaFor(obj)
	if err := Authorize(c, obj, Delete); err != nil {
		return err
	}
	return c.save(s, obj, Delete, time.Time{}, func(ctx context.Context, tx bun.Tx) (sql.Result, error) {
		return tx.NewDelete().Model(obj).WherePK().Exec(ctx)
	})
}

// save runs one Create, Update or Delete of obj in lux.Tx, every step on the c bound to it: the
// stored row of an update read FOR UPDATE (version is the updated_at obj was loaded with), then
// for a save the FieldPolicy, BeforeSave and validation, for a delete BeforeDelete, then stmt
// (see exec) and AfterSave or AfterDelete. Any error rolls it all back.
func (c *Ctx) save(s *schema, obj Model, op Action, version time.Time, stmt func(ctx context.Context, tx bun.Tx) (sql.Result, error)) error {
	return Tx(c, func(c *Ctx) error {
		ref := obj.record().Ref
		var old Model
		if _, inv := obj.(Invalidator); op == Update || op == Delete && inv {
			var err error
			if old, err = c.stored(s, ref); err != nil {
				return err
			}
		}
		if op == Update {
			if old == nil {
				return NotFound(s.name + " not found")
			}
			// Bun writes times cut to the microsecond
			if !old.record().UpdatedAt.Equal(version.Truncate(time.Microsecond)) {
				return Conflict(s.name + " was changed by someone else; reload it and try again")
			}
		}
		rec := obj.record()
		// restored, not cleared: a hook may save obj again
		defer func(prev *saving) { rec.saving = prev }(rec.saving)
		if op == Delete {
			rec.saving = nil // the delete hooks see no change
			if h, ok := obj.(BeforeDeleter); ok {
				if err := h.BeforeDelete(c); err != nil {
					return err
				}
			}
		} else {
			rec.saving = &saving{s: s, old: old}
			if err := s.authorizeFields(c, old, obj); err != nil {
				return err
			}
			if h, ok := obj.(BeforeSaver); ok {
				if err := h.BeforeSave(c, op); err != nil {
					return err
				}
			}
			if err := validate(c, s, obj); err != nil {
				return err
			}
			s.fillEmpty(obj)
		}
		keys, err := c.exec(s, ref, obj, old, op, op == Update, stmt)
		if err != nil {
			return err
		}
		if op == Delete {
			c.changed(s.name, ref, nil)
		} else {
			c.changed(s.name, ref, obj) // a rollback must not leave cached entries of the new state
		}
		for _, k := range keys {
			c.changed(k.name, k.ref, nil)
		}
		if h, ok := obj.(AfterDeleter); ok && op == Delete {
			return h.AfterDelete(c)
		}
		if h, ok := obj.(AfterSaver); ok && op != Delete {
			return h.AfterSave(c, op)
		}
		return nil
	})
}

// IsNoRows: a single-row scan found nothing, through Bun (sql.ErrNoRows) or pgx (pgx.ErrNoRows
// wraps it).
func IsNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }

// stored is the row ref of s read FOR UPDATE in c's transaction, nil when there is none.
func (c *Ctx) stored(s *schema, ref string) (Model, error) {
	old := s.newObject()
	err := c.tx.tx.NewSelect().Model(old).Where("?TableAlias.ref = ?", ref).For("UPDATE").Scan(c.Context())
	if IsNoRows(err) {
		return nil, nil
	}
	return old, err
}

// write runs stmt alone in lux.Tx, for a write with no object in memory; see exec.
func (c *Ctx) write(s *schema, ref string, obj Model, op Action, conflict bool, stmt func(ctx context.Context, tx bun.Tx) (sql.Result, error)) ([]change, error) {
	var keys []change
	err := Tx(c, func(c *Ctx) error {
		var err error
		keys, err = c.exec(s, ref, obj, nil, op, conflict, stmt)
		return err
	})
	return keys, err
}

// exec runs stmt on s ref in c's transaction and tells every process to drop ref's entries and
// those of the objects obj's Invalidates names (lux.Invalidator), and what theirs name in turn
// (cascade): for Create the new values, for Update and Delete also those of old, the stored row
// save read. It returns those objects. An Update changing a lux:"immutable" field of old fails.
// No row affected is 404, or 409 with conflict when the row still exists.
func (c *Ctx) exec(s *schema, ref string, obj, old Model, op Action, conflict bool, stmt func(ctx context.Context, tx bun.Tx) (sql.Result, error)) ([]change, error) {
	ctx, tx := c.Context(), c.tx.tx
	_, inv := obj.(Invalidator)
	if old != nil && op == Update {
		if err := s.checkImmutable(old, obj); err != nil {
			return nil, err
		}
	}
	var keys []change
	if inv {
		if old != nil {
			keys = c.App.invalidatedBy(old)
		}
		keys = mergeKeys(keys, c.App.invalidatedBy(obj))
	}
	res, err := stmt(ctx, tx)
	if err != nil {
		return nil, uniqueError(s, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		exists := false
		if conflict {
			if exists, err = tx.NewSelect().Table(s.table).Where("ref = ?", ref).Exists(ctx); err != nil {
				return nil, err
			}
		}
		if exists {
			return nil, Conflict(s.name + " was changed by someone else; reload it and try again")
		}
		return nil, NotFound(s.name + " not found")
	}
	keys, announced, err := c.App.cascade(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	if old != nil {
		announced = mergeKeys(announced, c.App.announcedBy(old))
	}
	announced = mergeKeys(announced, c.App.announcedBy(obj))
	if op != Create {
		if _, err := tx.ExecContext(ctx, "SELECT pg_notify(?, ?)", notifyChannel, s.name+"/"+ref); err != nil {
			return nil, err
		}
	}
	for _, k := range keys {
		if _, err := tx.ExecContext(ctx, "SELECT pg_notify(?, ?)", notifyChannel, k.name+"/"+k.ref); err != nil {
			return nil, err
		}
	}
	if err := notifyChanged(ctx, tx, s.name, ref, obj, old, mergeKeys(append([]change{}, keys...), announced)); err != nil {
		return nil, err
	}
	return keys, nil
}

// checkImmutable refuses an update whose lux:"immutable" fields differ from the stored row old.
func (s *schema) checkImmutable(old, obj Model) error {
	ov, nv := reflect.ValueOf(old).Elem(), reflect.ValueOf(obj).Elem()
	for i := range s.fields {
		f := &s.fields[i]
		if f.immutable && f.differs(ov, nv) {
			return InvalidField(f.column, "can't be changed")
		}
	}
	return nil
}

// sameValue compares two column values as Postgres stores them: times truncated to the
// microsecond (as Bun writes them), an empty slice or map like nil.
func sameValue(a, b reflect.Value) bool {
	if a.Kind() == reflect.Pointer {
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		a, b = a.Elem(), b.Elem()
	}
	if (a.Kind() == reflect.Slice || a.Kind() == reflect.Map) && a.Len() == 0 && b.Len() == 0 {
		return true
	}
	if t, ok := a.Interface().(time.Time); ok {
		return t.Truncate(time.Microsecond).Equal(b.Interface().(time.Time).Truncate(time.Microsecond))
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

// differs: a write of obj sets column f. On update its value is not the stored row old's
// (sameValue); on create (old is the zero Value) it has one.
func (f *field) differs(old, obj reflect.Value) bool {
	v := obj.FieldByIndex(f.index)
	if !old.IsValid() {
		return !isEmpty(v)
	}
	return !sameValue(old.FieldByIndex(f.index), v)
}

// Invalidate drops the cache entries of T ref in every process, after a write done with plain
// Bun or SQL, and, when T is an Invalidator, those its Invalidates names, cascading as a write
// through lux does. Call it for each changed row, or for the objects whose cached entries hold
// the changed rows, e.g. a list after a bulk update of its todos.
func Invalidate[T any, PT interface {
	*T
	Model
}](app *App, ref string) error {
	ctx := context.Background()
	keys, _, err := app.cascade(ctx, app.db, []change{{name: schemaOf[T](app).name, ref: ref}})
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := app.db.ExecContext(ctx, "SELECT pg_notify(?, ?)", notifyChannel, k.name+"/"+k.ref); err != nil {
			return err
		}
		app.dropCached(k.name, k.ref)
	}
	return nil
}

// touchPrefix marks a lux_cache notification that drops only a cached row (Touch).
const touchPrefix = "touch:"

// Touch sets updated_at of the T rows with refs to now, as Ruby's touch does, and drops their
// cached rows in every process once c's transaction, if any, ends, so an object loaded after it
// saves without a conflict. Their cached exports stay: touch what a write moves up a list ordered
// by updated_at (the space of a changed board) and whose exports hold nothing of updated_at;
// what an export holds of the write drops through Invalidates.
func Touch[T any, PT interface {
	*T
	Model
}](c *Ctx, refs ...string) error {
	s := schemaOf[T](c.App)
	seen := map[string]bool{}
	var valid []string
	for _, ref := range refs {
		if refPattern.MatchString(ref) && !seen[ref] {
			seen[ref] = true
			valid = append(valid, ref)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	ctx := c.Context()
	if _, err := c.DB().NewUpdate().Table(s.table).Set("updated_at = ?", now()).Where("ref IN (?)", bun.List(valid)).Exec(ctx); err != nil {
		return err
	}
	for _, ref := range valid {
		if _, err := c.DB().ExecContext(ctx, "SELECT pg_notify(?, ?)", notifyChannel, touchPrefix+s.name+"/"+ref); err != nil {
			return err
		}
		if c.tx != nil {
			*c.tx.changes = append(*c.tx.changes, change{name: s.name, ref: ref, touch: true})
		} else {
			c.App.rows.Delete(rowKey(s.name, ref))
		}
	}
	return nil
}

// uniqueError turns a unique violation of the ref, a lux:"unique" field or a unique Index into a
// field error.
func uniqueError(s *schema, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		if col, ok := s.uniques[pgErr.ConstraintName]; ok {
			return InvalidField(col, "is already taken")
		}
	}
	return err
}

// validate runs the lux tag rules, then the model's Validate.
func validate(c *Ctx, s *schema, obj Model) error {
	v := reflect.ValueOf(obj).Elem()
	verr := &Error{Status: 400, Code: "invalid_request", Fields: map[string]string{}}
	var msgs []string
	for i := range s.fields {
		f := &s.fields[i]
		if f.record {
			continue
		}
		if msg := checkField(f, v.FieldByIndex(f.index)); msg != "" {
			verr.Fields[f.column] = msg
			msgs = append(msgs, f.column+" "+msg)
		}
	}
	if len(msgs) > 0 {
		verr.Message = strings.Join(msgs, ", ")
		return verr
	}
	if val, ok := obj.(Validator); ok {
		return val.Validate(c)
	}
	return nil
}

func checkField(f *field, v reflect.Value) string {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			if f.required {
				return "is required"
			}
			return ""
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.String:
		s := v.String()
		if f.required && strings.TrimSpace(s) == "" {
			return "is required"
		}
		n := utf8.RuneCountInString(s)
		if f.max != nil && n > *f.max {
			return fmt.Sprintf("is too long (max %d)", *f.max)
		}
		if f.min != nil && n < *f.min {
			return fmt.Sprintf("is too short (min %d)", *f.min)
		}
		if f.email && s != "" {
			if addr, err := mail.ParseAddress(s); err != nil || addr.Address != s {
				return "must be a valid email"
			}
		}
	case reflect.Int, reflect.Int32, reflect.Int64, reflect.Float64:
		var n float64
		if v.Kind() == reflect.Float64 {
			n = v.Float()
		} else {
			n = float64(v.Int())
		}
		if f.max != nil && n > float64(*f.max) {
			return fmt.Sprintf("must be at most %d", *f.max)
		}
		if f.min != nil && n < float64(*f.min) {
			return fmt.Sprintf("must be at least %d", *f.min)
		}
	case reflect.Slice, reflect.Map:
		if f.required && v.Len() == 0 {
			return "is required"
		}
	}
	return ""
}
