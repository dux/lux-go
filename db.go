package lux

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	obj, err := loadOne(c.Context(), c.App, c.db(), s, pgx.Identifier{column}.Sanitize()+" = $1", value)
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

// Select runs "SELECT <columns> FROM <table> " + sql. It checks no policy: the query scopes the
// list.
func Select[T any, PT interface {
	*T
	Model
}](c *Ctx, sql string, args ...any) ([]PT, error) {
	s := schemaOf[T](c.App)
	objs, err := query(c.Context(), c.App, c.db(), s, sql, args...)
	if err != nil {
		return nil, err
	}
	return typed[T, PT](objs), nil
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

// query loads objects, each stamped with the cache token taken before the read.
func query(ctx context.Context, app *App, db dbConn, s *schema, sql string, args ...any) ([]Model, error) {
	epoch := app.cache.Epoch()
	rows, err := db.Query(ctx, "SELECT "+s.columns+" FROM "+pgx.Identifier{s.table}.Sanitize()+" "+sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Model
	for rows.Next() {
		obj := s.newObject()
		if err := rows.Scan(s.scanTargets(obj)...); err != nil {
			return nil, err
		}
		s.utcTimes(obj)
		obj.record().epoch = epoch
		out = append(out, obj)
	}
	return out, rows.Err()
}

// loadOne is an unchecked load; nil when no row matches.
func loadOne(ctx context.Context, app *App, db dbConn, s *schema, where string, args ...any) (Model, error) {
	objs, err := query(ctx, app, db, s, "WHERE "+where+" LIMIT 1", args...)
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
		obj, err := loadOne(context.WithoutCancel(ctx), a, a.pool, s, "ref = $1", ref)
		if err != nil {
			return nil, err
		}
		if obj == nil {
			return nil, errNoRow
		}
		values := make([]any, len(s.fields))
		for i := range s.fields {
			values[i] = s.fields[i].value(obj)
		}
		return json.Marshal(values)
	})
	if errors.Is(err, errNoRow) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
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
	obj.record().epoch = since
	return obj, nil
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
	cols := make([]string, len(s.fields))
	args := make([]any, len(s.fields))
	for i := range s.fields {
		cols[i] = fmt.Sprintf("$%d", i+1)
		args[i] = s.fields[i].value(obj)
	}
	sql := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", pgx.Identifier{s.table}.Sanitize(), s.columns, strings.Join(cols, ", "))
	rec.epoch = c.App.cache.Epoch()
	_, err := c.db().Exec(c.Context(), sql, args...)
	if err == nil && c.tx != nil {
		c.changed(s.name, rec.Ref, obj) // a rollback must not leave exports of a row that never existed
	}
	return uniqueError(s, err)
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
	at := now()
	sets := []string{"updated_at = $3"}
	args := []any{rec.Ref, rec.UpdatedAt, at}
	for i := range s.fields {
		f := &s.fields[i]
		if f.record {
			continue
		}
		args = append(args, f.value(obj))
		sets = append(sets, fmt.Sprintf("%s = $%d", pgx.Identifier{f.column}.Sanitize(), len(args)))
	}
	sql := fmt.Sprintf("UPDATE %s SET %s WHERE ref = $1 AND updated_at = $2", pgx.Identifier{s.table}.Sanitize(), strings.Join(sets, ", "))
	if err := c.write(s, rec.Ref, sql, args, true); err != nil {
		return err
	}
	rec.UpdatedAt = at
	c.changed(s.name, rec.Ref, obj)
	return nil
}

// Delete removes obj after the Delete policy and invalidates its cache entries in every process.
func (c *Ctx) Delete(obj Model) error {
	s := c.App.schemaFor(obj)
	if err := Authorize(c, obj, Delete); err != nil {
		return err
	}
	ref := obj.record().Ref
	sql := fmt.Sprintf("DELETE FROM %s WHERE ref = $1", pgx.Identifier{s.table}.Sanitize())
	if err := c.write(s, ref, sql, []any{ref}, false); err != nil {
		return err
	}
	c.changed(s.name, ref, nil)
	return nil
}

// write runs one statement on s ref and its cache notification in one transaction (a savepoint
// inside lux.Tx). No row affected is 404, or 409 with conflict when the row still exists.
func (c *Ctx) write(s *schema, ref, sql string, args []any, conflict bool) error {
	ctx := c.Context()
	table := pgx.Identifier{s.table}.Sanitize()
	err := pgx.BeginFunc(ctx, c.db(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if conflict {
				if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+" WHERE ref = $1)", ref).Scan(&exists); err != nil {
					return err
				}
			}
			if exists {
				return Conflict(s.name + " was changed by someone else; reload it and try again")
			}
			return NotFound(s.name + " not found")
		}
		_, err = tx.Exec(ctx, "SELECT pg_notify($1, $2)", notifyChannel, s.name+"/"+ref)
		return err
	})
	return uniqueError(s, err)
}

// Invalidate drops the cache entries of T ref in every process, after a write done with raw SQL.
func Invalidate[T any, PT interface {
	*T
	Model
}](app *App, ref string) error {
	s := schemaOf[T](app)
	if _, err := app.pool.Exec(context.Background(), "SELECT pg_notify($1, $2)", notifyChannel, s.name+"/"+ref); err != nil {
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
