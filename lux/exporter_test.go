package lux

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/uptrace/bun"
)

// writer, shelf and note are Exporters: a note embeds its writer and readers, and announces its
// shelf without dropping it.
type writer struct {
	bun.BaseModel `bun:"table:writers"`
	Record
	Name  string `bun:"name"`
	Email string `bun:"email"`
}

type shelf struct {
	bun.BaseModel `bun:"table:shelves"`
	Record
	Name string `bun:"name"`
}

type note struct {
	bun.BaseModel `bun:"table:notes"`
	Record
	ShelfRef   string   `bun:"shelf_ref"`
	WriterRef  string   `bun:"writer_ref"`
	ReaderRefs []string `bun:"reader_refs,array"`
	Title      string   `bun:"title"`
	Body       string   `bun:"body"`
}

var writerBuilds, shelfBuilds, noteBuilds atomic.Int32

func (w *writer) Export(*Ctx) (map[string]any, error) {
	writerBuilds.Add(1)
	return map[string]any{"ref": w.Ref, "name": w.Name, "email": w.Email}, nil
}
func (*writer) ShortKeys() []string    { return []string{"ref", "name", "email"} }
func (*writer) InlineKeys() []string   { return []string{"ref", "name"} }
func (*writer) Can(*Ctx, Action) error { return nil }

func (s *shelf) Export(*Ctx) (map[string]any, error) {
	shelfBuilds.Add(1)
	return map[string]any{"ref": s.Ref, "name": s.Name}, nil
}
func (*shelf) ShortKeys() []string    { return []string{"ref", "name"} }
func (*shelf) Can(*Ctx, Action) error { return nil }

func (n *note) Export(*Ctx) (map[string]any, error) {
	noteBuilds.Add(1)
	return map[string]any{"ref": n.Ref, "title": n.Title, "body": n.Body, "shelf_ref": n.ShelfRef,
		"writer_ref": n.WriterRef, "reader_refs": n.ReaderRefs}, nil
}
func (*note) ShortKeys() []string {
	return []string{"ref", "title", "shelf_ref", "writer_ref", "reader_refs"}
}
func (*note) Embeds() []Embed {
	return []Embed{EmbedOf[writer]("writer_ref", "writer"),
		EmbedWhere("reader_refs", "readers", func(w *writer) bool { return w.Email != "" })}
}
func (n *note) Includes() []Key      { return []Key{KeyOf[shelf](n.ShelfRef)} }
func (n *note) Announces() []Key     { return []Key{KeyOf[shelf](n.ShelfRef)} }
func (n *note) Channels() []string   { return []string{"shelf:" + n.ShelfRef} }
func (*note) Can(*Ctx, Action) error { return nil }

func registerShelves(a *App) {
	Register[writer](a, "writer")
	Register[shelf](a, "shelf")
	Register[note](a, "note")
}

// asJSON is v as decoded JSON, the shape a client gets.
func asJSON(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// The full export is built once per object until a write drops it; the short is its ShortKeys.
func TestExporterCachesFull(t *testing.T) {
	app := newApp(t, nil, registerShelves)
	c := system(app)
	w := &writer{Name: "Ann", Email: "ann@example.com"}
	s := &shelf{Name: "S"}
	mustCreate(t, c, w, s)
	n := &note{ShelfRef: s.Ref, WriterRef: w.Ref, Title: "T", Body: "long"}
	mustCreate(t, c, n)

	builds := noteBuilds.Load()
	for range 2 {
		got, err := Find[note](c, n.Ref)
		if err != nil {
			t.Fatal(err)
		}
		full, err := Full(c, got)
		if err != nil {
			t.Fatal(err)
		}
		if full.(map[string]any)["body"] != "long" {
			t.Fatalf("full = %v, want the body", full)
		}
		short, err := Short(c, got)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := short.(map[string]any)["body"]; ok {
			t.Fatalf("short = %v, want no body", short)
		}
	}
	if d := noteBuilds.Load() - builds; d != 1 {
		t.Fatalf("builds = %d, want 1", d)
	}

	n.Title = "T2"
	if err := c.Update(n); err != nil {
		t.Fatal(err)
	}
	got, err := Find[note](c, n.Ref)
	if err != nil {
		t.Fatal(err)
	}
	short, err := Short(c, got)
	if err != nil {
		t.Fatal(err)
	}
	if short.(map[string]any)["title"] != "T2" {
		t.Fatalf("short after update = %v", short)
	}
}

// Embeds replace refs with inline exports, filled on every read: a renamed writer shows at once
// while the notes stay cached, and a list loads each writer once.
func TestEmbedsInlineExports(t *testing.T) {
	app := newApp(t, nil, registerShelves)
	c := system(app)
	ann := &writer{Name: "Ann", Email: "ann@example.com"}
	bob := &writer{Name: "Bob", Email: "bob@example.com"}
	ghost := &writer{Name: "Ghost"}
	s := &shelf{Name: "S"}
	mustCreate(t, c, ann, bob, ghost, s)
	x := &note{ShelfRef: s.Ref, WriterRef: ann.Ref, ReaderRefs: []string{bob.Ref, "missingref000001", ghost.Ref, ann.Ref}, Title: "x"}
	y := &note{ShelfRef: s.Ref, WriterRef: ann.Ref, Title: "y"}
	mustCreate(t, c, x, y)

	list := func() []any {
		t.Helper()
		c := app.NewCtx(context.Background())
		out, err := ShortList(c, []*note{x, y})
		if err != nil {
			t.Fatal(err)
		}
		return asJSON(t, out).([]any)
	}
	inline := func(w *writer) map[string]any { return map[string]any{"ref": w.Ref, "name": w.Name} }

	got := list()
	want := []any{
		map[string]any{"ref": x.Ref, "title": "x", "shelf_ref": s.Ref, "writer": inline(ann), "readers": []any{inline(bob), inline(ann)}},
		map[string]any{"ref": y.Ref, "title": "y", "shelf_ref": s.Ref, "writer": inline(ann), "readers": []any{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shorts = %v\nwant %v", got, want)
	}

	notes := noteBuilds.Load()
	ann.Name = "Anna"
	if err := c.Update(ann); err != nil {
		t.Fatal(err)
	}
	got = list()
	if w := got[1].(map[string]any)["writer"].(map[string]any)["name"]; w != "Anna" {
		t.Fatalf("writer after rename = %v, want Anna", w)
	}
	if d := noteBuilds.Load() - notes; d != 0 {
		t.Fatalf("note builds after a writer rename = %d, want 0", d)
	}

	// a writer that is gone embeds as null
	if err := c.Delete(bob); err != nil {
		t.Fatal(err)
	}
	z := &note{ShelfRef: s.Ref, WriterRef: bob.Ref, Title: "z"}
	mustCreate(t, c, z)
	full, err := Full(app.NewCtx(context.Background()), z)
	if err != nil {
		t.Fatal(err)
	}
	m := full.(map[string]any)
	if v, ok := m["writer"]; !ok || v != nil {
		t.Fatalf("writer of a deleted writer = %v (present %v), want null", v, ok)
	}
	if _, ok := m["writer_ref"]; ok {
		t.Fatal("writer_ref stays beside its embed")
	}
}

// ShortsOf keeps the order of refs, once each, and leaves out what is missing.
func TestShortsOfKeepsOrder(t *testing.T) {
	app := newApp(t, nil, registerShelves)
	c := system(app)
	s := &shelf{Name: "S"}
	mustCreate(t, c, s)
	a, b := &note{ShelfRef: s.Ref, Title: "a"}, &note{ShelfRef: s.Ref, Title: "b"}
	mustCreate(t, c, a, b)

	out, err := ShortsOf[note](app.NewCtx(context.Background()), []string{b.Ref, "missingref000001", a.Ref, b.Ref})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, v := range out {
		titles = append(titles, v.(map[string]any)["title"].(string))
	}
	if !slices.Equal(titles, []string{"b", "a"}) {
		t.Fatalf("titles = %v, want [b a]", titles)
	}
}

// A write's change frame carries what it announces, whose cache entries stay.
func TestAnnouncesKeepCache(t *testing.T) {
	app := newApp(t, nil, registerShelves)
	app.SessionChannels(func(c *Ctx) []string { return strings.Fields(c.R.Header.Get("X-Test-Channels")) })
	srv := streamServer(t, app)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go app.Listen(ctx)
	waitListening(t, app.pool)
	c := system(app)
	s := &shelf{Name: "S"}
	mustCreate(t, c, s)
	if _, err := Full(c, s); err != nil {
		t.Fatal(err)
	}
	builds := shelfBuilds.Load()

	conn := openStream(t, srv.URL, "shelf:"+s.Ref)
	waitSubscribers(t, app, "shelf:"+s.Ref, 1)
	n := &note{ShelfRef: s.Ref, Title: "n"}
	mustCreate(t, c, n)

	var frame struct {
		Data struct{ Keys []string }
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(conn.next(t), "data: ")), &frame); err != nil {
		t.Fatal(err)
	}
	if want := []string{"note/" + n.Ref, "shelf/" + s.Ref}; !slices.Equal(frame.Data.Keys, want) {
		t.Fatalf("keys = %v, want %v", frame.Data.Keys, want)
	}
	got, err := Find[shelf](c, s.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Full(c, got); err != nil {
		t.Fatal(err)
	}
	if d := shelfBuilds.Load() - builds; d != 0 {
		t.Fatalf("shelf builds after an announcing write = %d, want 0", d)
	}
}

// Touch moves updated_at and drops the cached row, so a later load saves without a conflict,
// while the cached export stays.
func TestTouchKeepsExports(t *testing.T) {
	app := newApp(t, nil, registerShelves)
	c := system(app)
	s := &shelf{Name: "S"}
	mustCreate(t, c, s)
	loaded, err := LoadOne[shelf](c, s.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Full(c, loaded); err != nil {
		t.Fatal(err)
	}
	builds := shelfBuilds.Load()

	if err := Tx(c, func(c *Ctx) error { return Touch[shelf](c, s.Ref, s.Ref, "not a ref") }); err != nil {
		t.Fatal(err)
	}
	touched, err := LoadOne[shelf](c, s.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if !touched.UpdatedAt.After(loaded.UpdatedAt) {
		t.Fatalf("updated_at %v, want after %v", touched.UpdatedAt, loaded.UpdatedAt)
	}
	if _, err := Full(c, touched); err != nil {
		t.Fatal(err)
	}
	if d := shelfBuilds.Load() - builds; d != 0 {
		t.Fatalf("shelf builds after a touch = %d, want 0", d)
	}
	touched.Name = "S2"
	if err := c.Update(touched); err != nil {
		t.Fatalf("update after a touch: %v", err)
	}
}
