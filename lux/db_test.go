package lux

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/uptrace/bun"
)

func TestIsNoRows(t *testing.T) {
	if !IsNoRows(pgx.ErrNoRows) || !IsNoRows(fmt.Errorf("load: %w", sql.ErrNoRows)) || IsNoRows(nil) || IsNoRows(errors.New("no rows")) {
		t.Error("IsNoRows")
	}
}

// A plain Bun query on c.DB() inside lux.Tx sees the transaction's writes; outside it does not,
// and a rollback leaves nothing.
func TestBunQueryUsesLuxTx(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	ctx := context.Background()
	boom := errors.New("boom")
	err := Tx(as(app, ann), func(c *Ctx) error {
		if err := c.Create(&Project{Name: "Draft", OwnerRef: ann.Ref}); err != nil {
			return err
		}
		inside, err := c.DB().NewSelect().Model((*Project)(nil)).Where("name = ?", "Draft").Count(ctx)
		if err != nil || inside != 1 {
			t.Errorf("inside the tx: %d rows, %v", inside, err)
		}
		outside, err := app.DB().NewSelect().Model((*Project)(nil)).Where("name = ?", "Draft").Count(ctx)
		if err != nil || outside != 0 {
			t.Errorf("outside the tx: %d rows, %v", outside, err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx err = %v", err)
	}
	if n, err := app.DB().NewSelect().Model((*Project)(nil)).Count(ctx); err != nil || n != 0 {
		t.Errorf("after rollback: %d rows, %v", n, err)
	}
}

// Every scan is UTC, whatever the process time zone, so times compare and encode the same.
func TestScansReturnUTC(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("UTC+3", 3*3600)
	t.Cleanup(func() { time.Local = local })

	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	var got User
	if err := app.DB().NewSelect().Model(&got).Where("ref = ?", ann.Ref).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.CreatedAt.Location() != time.UTC || !got.CreatedAt.Equal(ann.CreatedAt) {
		t.Errorf("created_at = %v, want %v in UTC", got.CreatedAt, ann.CreatedAt)
	}
}

func TestPoolTimeZoneUTC(t *testing.T) {
	app := newApp(t, nil, nil)
	var tz string
	if err := app.DB().QueryRowContext(context.Background(), "SHOW TimeZone").Scan(&tz); err != nil {
		t.Fatal(err)
	}
	if tz != "UTC" {
		t.Errorf("TimeZone = %q", tz)
	}
}

// Create stamps the creator (unless set) and the updater; Update stamps the updater unless the
// context has no user.
func TestUpdaterStamps(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	if ann.CreatorRef != "" || ann.UpdaterRef != "" {
		t.Errorf("system create: creator %q, updater %q", ann.CreatorRef, ann.UpdaterRef)
	}
	bob := createUser(t, app, "bob@example.com", "Bob")
	p := createProject(t, app, ann, "Alpha", bob)
	if p.CreatorRef != ann.Ref || p.UpdaterRef != ann.Ref {
		t.Errorf("create as ann: creator %q, updater %q", p.CreatorRef, p.UpdaterRef)
	}
	p.Name = "Beta"
	if err := as(app, bob).Update(p); err != nil {
		t.Fatal(err)
	}
	if p.CreatorRef != ann.Ref || p.UpdaterRef != bob.Ref {
		t.Errorf("update as bob: creator %q, updater %q", p.CreatorRef, p.UpdaterRef)
	}
	p.Name = "Gamma"
	if err := system(app).Update(p); err != nil {
		t.Fatal(err)
	}
	var got Project
	if err := app.DB().NewSelect().Model(&got).Where("ref = ?", p.Ref).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Name != "Gamma" || got.CreatorRef != ann.Ref || got.UpdaterRef != bob.Ref {
		t.Errorf("stored after system update = %q, creator %q, updater %q", got.Name, got.CreatorRef, got.UpdaterRef)
	}

	seeded := &Project{Record: Record{CreatorRef: ann.Ref}, Name: "Seeded", OwnerRef: ann.Ref}
	if err := system(app).Create(seeded); err != nil {
		t.Fatal(err)
	}
	if seeded.CreatorRef != ann.Ref || seeded.UpdaterRef != "" {
		t.Errorf("seeded: creator %q, updater %q", seeded.CreatorRef, seeded.UpdaterRef)
	}
}

type Note struct {
	bun.BaseModel `bun:"table:notes"`
	Record
	Title string `bun:"title" lux:"required"`
	Slug  string `bun:"slug" lux:"immutable"`
}

func (n *Note) Short(*Ctx) (any, error) { return map[string]string{"ref": n.Ref}, nil }
func (n *Note) Full(*Ctx) (any, error)  { return map[string]string{"ref": n.Ref}, nil }
func (*Note) Can(*Ctx, Action) error    { return nil }

// hookStep appends step to c.Var["hooks"], which every copy of c shares.
func hookStep(c *Ctx, step string) {
	steps, _ := c.Var["hooks"].([]string)
	c.Var["hooks"] = append(steps, step)
}

func (n *Note) BeforeSave(c *Ctx, op Action) error {
	hookStep(c, "before "+string(op))
	n.Title = strings.TrimSpace(n.Title)
	if n.Title == "fail before" {
		return errors.New("before failed")
	}
	return nil
}

func (n *Note) Validate(c *Ctx) error {
	hookStep(c, "validate")
	return nil
}

// AfterSave checks it runs inside the write's transaction, then writes an Audit with c.
func (n *Note) AfterSave(c *Ctx, op Action) error {
	hookStep(c, "after "+string(op))
	inside, err := c.DB().NewSelect().Model((*Note)(nil)).Where("ref = ? AND title = ?", n.Ref, n.Title).Exists(c.Context())
	if err != nil {
		return err
	}
	outside, err := c.App.DB().NewSelect().Model((*Note)(nil)).Where("ref = ? AND title = ?", n.Ref, n.Title).Exists(context.Background())
	if err != nil {
		return err
	}
	if !inside || outside {
		return errors.New("AfterSave runs outside the write's transaction")
	}
	if err := c.Create(&Audit{NoteRef: n.Ref, Op: string(op)}); err != nil {
		return err
	}
	if n.Title == "fail after" {
		return errors.New("after failed")
	}
	return nil
}

func (n *Note) BeforeDelete(c *Ctx) error {
	hookStep(c, "before delete")
	return nil
}

func (n *Note) AfterDelete(c *Ctx) error {
	hookStep(c, "after delete")
	return c.Create(&Audit{NoteRef: n.Ref, Op: "delete"})
}

type Audit struct {
	bun.BaseModel `bun:"table:audits"`
	Record
	NoteRef string `bun:"note_ref"`
	Op      string `bun:"op"`
}

func (*Audit) Short(*Ctx) (any, error) { return nil, nil }
func (*Audit) Full(*Ctx) (any, error)  { return nil, nil }
func (*Audit) Can(*Ctx, Action) error  { return nil }

func registerNotes(app *App) {
	Register[Note](app, "note")
	Register[Audit](app, "audit")
}

func audits(t *testing.T, app *App) []*Audit {
	t.Helper()
	var out []*Audit
	if err := app.DB().NewSelect().Model(&out).Order("created_at").Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	return out
}

func countNotes(t *testing.T, app *App) int64 {
	t.Helper()
	n, err := app.DB().NewSelect().Model((*Note)(nil)).Count(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestHooksOrder(t *testing.T) {
	app := newApp(t, nil, registerNotes)
	ann := createUser(t, app, "ann@example.com", "Ann")
	c := as(app, ann)
	n := &Note{Title: "  First  ", Slug: "first"}
	if err := c.Create(n); err != nil {
		t.Fatal(err)
	}
	if n.Title != "First" {
		t.Errorf("BeforeSave did not normalize: %q", n.Title)
	}
	n.Title = "Second"
	if err := c.Update(n); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(n); err != nil {
		t.Fatal(err)
	}
	want := []string{"before create", "validate", "after create", "before update", "validate", "after update", "before delete", "after delete"}
	if got, _ := c.Var["hooks"].([]string); !slices.Equal(got, want) {
		t.Errorf("hooks = %v, want %v", got, want)
	}
	var ops []string
	for _, a := range audits(t, app) {
		ops = append(ops, a.Op)
		if a.NoteRef != n.Ref || a.CreatorRef != ann.Ref {
			t.Errorf("audit %s: note %q, creator %q", a.Op, a.NoteRef, a.CreatorRef)
		}
	}
	if !slices.Equal(ops, []string{"create", "update", "delete"}) {
		t.Errorf("audits = %v", ops)
	}

	// BeforeSave runs before validation: blank after trimming is refused
	var e *Error
	if err := c.Create(&Note{Title: "   "}); !errors.As(err, &e) || e.Fields["title"] != "is required" {
		t.Errorf("blank title err = %v", err)
	}
}

// A hook error rolls back the write and what the hooks wrote; a hook's write inside lux.Tx joins
// the outer transaction.
func TestHookErrorRollsBack(t *testing.T) {
	app := newApp(t, nil, registerNotes)
	c := system(app)
	for _, title := range []string{"fail before", "fail after"} {
		if err := c.Create(&Note{Title: title}); err == nil || !strings.Contains(err.Error(), "failed") {
			t.Errorf("create %q err = %v", title, err)
		}
	}
	if n, a := countNotes(t, app), len(audits(t, app)); n != 0 || a != 0 {
		t.Errorf("after failed creates: %d notes, %d audits", n, a)
	}

	n := &Note{Title: "Kept"}
	if err := c.Create(n); err != nil {
		t.Fatal(err)
	}
	loaded := n.UpdatedAt
	n.Title = "fail after"
	if err := c.Update(n); err == nil {
		t.Fatal("update with failing AfterSave succeeded")
	}
	if !n.UpdatedAt.Equal(loaded) {
		t.Errorf("updated_at after a failed update = %v, want %v", n.UpdatedAt, loaded)
	}
	var got Note
	if err := app.DB().NewSelect().Model(&got).Where("ref = ?", n.Ref).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Title != "Kept" || len(audits(t, app)) != 1 {
		t.Errorf("after a failed update: title %q, %d audits", got.Title, len(audits(t, app)))
	}

	boom := errors.New("boom")
	err := Tx(c, func(c *Ctx) error {
		if err := c.Create(&Note{Title: "Inner"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx err = %v", err)
	}
	if n, a := countNotes(t, app), len(audits(t, app)); n != 1 || a != 1 {
		t.Errorf("after a rolled back Tx: %d notes, %d audits", n, a)
	}
}

func TestImmutable(t *testing.T) {
	app := newApp(t, nil, registerNotes)
	ann := createUser(t, app, "ann@example.com", "Ann")
	c := as(app, ann)
	n := &Note{Title: "Note", Slug: "note"}
	if err := c.Create(n); err != nil {
		t.Fatal(err)
	}
	n.Slug = "other"
	var e *Error
	if err := c.Update(n); !errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Fields["slug"] != "can't be changed" {
		t.Errorf("Update changing slug err = %v", err)
	}
	n.Slug = "note"
	n.Title = "Renamed"
	if err := c.Update(n); err != nil {
		t.Fatal(err)
	}

	code, body := call(t, app, ann.Email, "note/update", `{"ref":"`+n.Ref+`","slug":"other"}`)
	if code != http.StatusBadRequest || !strings.Contains(body, `"slug":"can't be changed"`) {
		t.Errorf("note/update changing slug = %d %s", code, body)
	}
	code, body = call(t, app, ann.Email, "note/update", `{"ref":"`+n.Ref+`","slug":"note","title":"Via API"}`)
	if code != http.StatusOK {
		t.Errorf("note/update keeping slug = %d %s", code, body)
	}
	var got Note
	if err := app.DB().NewSelect().Model(&got).Where("ref = ?", n.Ref).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Slug != "note" || got.Title != "Via API" {
		t.Errorf("stored = %q %q", got.Slug, got.Title)
	}
}

type Badge struct {
	bun.BaseModel `bun:"table:badges"`
	Record
	Title  string `bun:"title"`
	Pinned bool   `bun:"pinned"`
}

func (b *Badge) Short(*Ctx) (any, error) { return map[string]string{"ref": b.Ref}, nil }
func (b *Badge) Full(*Ctx) (any, error)  { return map[string]string{"ref": b.Ref}, nil }
func (*Badge) Can(*Ctx, Action) error    { return nil }

// CanSet: only a system job pins a badge.
func (*Badge) CanSet(_ *Ctx, column string) error {
	if column == "pinned" {
		return errors.New("is for moderators")
	}
	return nil
}

func wantForbiddenField(t *testing.T, err error, field, msg string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusForbidden || e.Fields[field] != msg {
		t.Errorf("err = %v, want 403 %s %s", err, field, msg)
	}
}

// CanSet is asked about a column a create sets and an update changes, never for a system job.
func TestFieldPolicy(t *testing.T) {
	app := newApp(t, nil, func(a *App) { Register[Badge](a, "badge") })
	ann := createUser(t, app, "ann@example.com", "Ann")
	c := as(app, ann)
	wantForbiddenField(t, c.Create(&Badge{Title: "x", Pinned: true}), "pinned", "is for moderators")
	b := &Badge{Title: "x"}
	if err := c.Create(b); err != nil {
		t.Fatal(err)
	}
	b.Pinned = true
	wantForbiddenField(t, c.Update(b), "pinned", "is for moderators")
	if err := system(app).Update(b); err != nil {
		t.Fatal(err)
	}
	// an unchanged restricted column is not asked about
	b.Title = "y"
	if err := c.Update(b); err != nil {
		t.Fatal(err)
	}
	code, body := call(t, app, ann.Email, "badge/update", `{"ref":"`+b.Ref+`","pinned":false}`)
	if code != http.StatusForbidden || !strings.Contains(body, `"pinned":"is for moderators"`) {
		t.Errorf("badge/update unpinning = %d %s", code, body)
	}

	// a stale copy is a conflict, not a refusal of the columns someone else changed
	var stale Badge
	if err := app.DB().NewSelect().Model(&stale).Where("ref = ?", b.Ref).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.Pinned = false
	if err := system(app).Update(b); err != nil {
		t.Fatal(err)
	}
	stale.Title = "z"
	var e *Error
	if err := c.Update(&stale); !errors.As(err, &e) || e.Status != http.StatusConflict {
		t.Errorf("stale update err = %v, want 409", err)
	}
}

// lux owns the Record: only a system job presets the ref or the creator, and nobody changes
// ref, created_at or creator_ref.
func TestRecordColumnsAreLuxOwned(t *testing.T) {
	app := newApp(t, nil, registerNotes)
	ann := createUser(t, app, "ann@example.com", "Ann")
	bob := createUser(t, app, "bob@example.com", "Bob")
	c := as(app, ann)
	wantForbiddenField(t, c.Create(&Note{Record: Record{Ref: "annpickedref0001"}, Title: "x"}), "ref", "can't be set")
	wantForbiddenField(t, c.Create(&Note{Record: Record{CreatorRef: bob.Ref}, Title: "x"}), "creator_ref", "can't be set")
	if err := system(app).Create(&Note{Record: Record{Ref: "seedref000000001", CreatorRef: bob.Ref}, Title: "x"}); err != nil {
		t.Fatal(err)
	}
	n := &Note{Title: "Note"}
	if err := c.Create(n); err != nil {
		t.Fatal(err)
	}
	var e *Error
	for col, change := range map[string]func(){
		"creator_ref": func() { n.CreatorRef = bob.Ref },
		"created_at":  func() { n.CreatedAt = n.CreatedAt.Add(-time.Hour) },
	} {
		saved := n.Record
		change()
		if err := system(app).Update(n); !errors.As(err, &e) || e.Fields[col] != "can't be changed" {
			t.Errorf("update changing %s err = %v", col, err)
		}
		n.Record = saved
	}
}

// Bun writes times cut to the microsecond, so an immutable time read back equals the one still
// in memory with its nanoseconds; rounding would see .345678700 as .345679.
func TestSameValueTruncatesTimes(t *testing.T) {
	stored := time.Date(2026, 1, 2, 3, 4, 5, 345678000, time.UTC)
	same := func(a, b time.Time) bool { return sameValue(reflect.ValueOf(a), reflect.ValueOf(b)) }
	if !same(stored, stored.Add(700*time.Nanosecond)) {
		t.Error("stored time differs from the in-memory one it was written from")
	}
	if same(stored, stored.Add(time.Microsecond)) {
		t.Error("times a microsecond apart are the same")
	}
}
