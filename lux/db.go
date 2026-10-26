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
// each scanned row.
type epochHook struct{ cache *cache.Cache }

func (h epochHook) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return context.WithValue(ctx, epochKey{}, h.cache.Epoch())
}

func (epochHook) AfterQuery(context.Context, *bun.QueryEvent) {}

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
	since := a.cache.Epoch()
	raw, err := a.cache.FetchSince(rowKey(s.name, ref), a.Config.Cache.TTL, since, func() ([]byte, error) {
		// shared by concurrent callers, so one canceled request does not fail the others
		obj, err := loadOne(context.WithoutCancel(ctx), a.db, s, "ref = ?", ref)
		if err != nil {
			return nil, err
		}
		if obj == nil {
			return nil, errNoRow
		}
		return s.encodeRow(obj)
	})
	if errors.Is(err, errNoRow) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.decodeRow(raw, ref, since)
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
	store := c.App.cache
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
			if raw, ok := store.Get(rowKey(s.name, ref)); ok {
				obj, err := s.decodeRow(raw, ref, since)
				if err != nil {
					return nil, err
				}
				out[ref] = obj.(PT)
				continue
			}
		}
		misses = append(misses, ref)
	}
	if len(misses) == 0 {
		return out, nil
	}
	objs, err := selectModels(c.Context(), c.DB(), s, func(q *bun.SelectQuery) *bun.SelectQuery {
		return q.Where("?TableAlias.ref IN (?)", bun.In(misses))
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

// Create inserts obj: a random ref unless one is set, timestamps and the creator, then the Create
// policy and validation.
func (c *Ctx) Create(obj Model) error {
	s := c.App.schemaFor(obj)
	rec := obj.record()
	if rec.Ref == "" {
		rec.Ref = newRef()
	} else if !refPattern.MatchString(rec.Ref) {
		return InvalidField("ref", "is invalid")
	}
	rec.CreatedAt = now()
	rec.UpdatedAt = rec.CreatedAt
	rec.CreatorRef = c.UserRef()
	if err := Authorize(c, obj, Create); err != nil {
		return err
	}
	if err := validate(c, s, obj); err != nil {
		return err
	}
	s.fillEmpty(obj)
	rec.epoch = c.App.cache.Epoch()
	keys, err := c.write(s, rec.Ref, obj, Create, false, func(ctx context.Context, tx bun.Tx) (sql.Result, error) {
		return tx.NewInsert().Model(obj).Exec(ctx)
	})
	if err != nil {
		return err
	}
	if c.tx != nil {
		c.changed(s.name, rec.Ref, obj) // a rollback must not leave cached entries of a row that never existed
	}
	for _, k := range keys {
		c.changed(k.name, k.ref, nil)
	}
	return nil
}

// Update saves every non-Record column of obj after the Update policy and validation, and
// invalidates its cache entries in every process. obj must be loaded: when the row's updated_at
// no longer matches obj's, someone else changed it and Update fails with a 409 conflict.
func (c *Ctx) Update(obj Model) error {
	s := c.App.schemaFor(obj)
	rec := obj.record()
	if err := Authorize(c, obj, Update); err != nil {
		return err
	}
	if err := validate(c, s, obj); err != nil {
		return err
	}
	s.fillEmpty(obj)
	cols := []string{"updated_at"}
	for i := range s.fields {
		if f := &s.fields[i]; !f.record {
			cols = append(cols, f.column)
		}
	}
	seen := rec.UpdatedAt
	rec.UpdatedAt = now()
	keys, err := c.write(s, rec.Ref, obj, Update, true, func(ctx context.Context, tx bun.Tx) (sql.Result, error) {
		return tx.NewUpdate().Model(obj).Column(cols...).WherePK().Where("updated_at = ?", seen).Exec(ctx)
	})
	if err != nil {
		rec.UpdatedAt = seen
		return err
	}
	c.changed(s.name, rec.Ref, obj)
	for _, k := range keys {
		c.changed(k.name, k.ref, nil)
	}
	return nil
}

// Delete removes obj after the Delete policy and invalidates its cache entries in every process.
func (c *Ctx) Delete(obj Model) error {
	s := c.App.schemaFor(obj)
	if err := Authorize(c, obj, Delete); err != nil {
		return err
	}
	ref := obj.record().Ref
	keys, err := c.write(s, ref, obj, Delete, false, func(ctx context.Context, tx bun.Tx) (sql.Result, error) {
		return tx.NewDelete().Model(obj).WherePK().Exec(ctx)
	})
	if err != nil {
		return err
	}
	c.changed(s.name, ref, nil)
	for _, k := range keys {
		c.changed(k.name, k.ref, nil)
	}
	return nil
}

// write runs stmt on s ref in one transaction (a savepoint inside lux.Tx) and tells every process
// to drop ref's entries and those of the objects obj's Invalidates names (lux.Invalidator): for
// Create the new values, for Update and Delete the stored row (read FOR UPDATE before stmt) and
// obj. It returns those objects. No row affected is 404, or 409 with conflict when the row still
// exists.
func (c *Ctx) write(s *schema, ref string, obj Model, op Action, conflict bool, stmt func(ctx context.Context, tx bun.Tx) (sql.Result, error)) ([]change, error) {
	var keys []change
	err := c.DB().RunInTx(c.Context(), nil, func(ctx context.Context, tx bun.Tx) error {
		keys = nil
		if _, ok := obj.(Invalidator); ok {
			if op != Create {
				old := s.newObject()
				err := tx.NewSelect().Model(old).Where("?TableAlias.ref = ?", ref).For("UPDATE").Scan(ctx)
				if err == nil {
					keys = c.App.invalidatedBy(old)
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			keys = mergeKeys(keys, c.App.invalidatedBy(obj))
		}
		res, err := stmt(ctx, tx)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			exists := false
			if conflict {
				if exists, err = tx.NewSelect().Table(s.table).Where("ref = ?", ref).Exists(ctx); err != nil {
					return err
				}
			}
			if exists {
				return Conflict(s.name + " was changed by someone else; reload it and try again")
			}
			return NotFound(s.name + " not found")
		}
		if op != Create {
			if _, err := tx.ExecContext(ctx, "SELECT pg_notify(?, ?)", notifyChannel, s.name+"/"+ref); err != nil {
				return err
			}
		}
		for _, k := range keys {
			if _, err := tx.ExecContext(ctx, "SELECT pg_notify(?, ?)", notifyChannel, k.name+"/"+k.ref); err != nil {
				return err
			}
		}
		return nil
	})
	return keys, uniqueError(s, err)
}

// Invalidate drops the cache entries of T ref in every process, after a write done with plain
// Bun or SQL. Call it for the objects whose cached entries hold the changed rows, e.g. a list
// after a bulk update of its todos.
func Invalidate[T any, PT interface {
	*T
	Model
}](app *App, ref string) error {
	s := schemaOf[T](app)
	if _, err := app.db.ExecContext(context.Background(), "SELECT pg_notify(?, ?)", notifyChannel, s.name+"/"+ref); err != nil {
		return err
	}
	app.dropCached(s.name, ref)
	return nil
}

// uniqueError turns a unique violation on <table>_<col>_key into a field error.
func uniqueError(s *schema, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		col := strings.TrimSuffix(strings.TrimPrefix(pgErr.ConstraintName, s.table+"_"), "_key")
		if pgErr.ConstraintName == s.table+"_pkey" {
			col = "ref"
		}
		if _, ok := s.byColumn[col]; ok {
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
