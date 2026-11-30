package lux

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"
)

type Card struct {
	bun.BaseModel `bun:"table:cards"`
	Record
	Title  string     `bun:"title"`
	Tags   []string   `bun:"tags,array"`
	DueAt  *time.Time `bun:"due_at"`
	Pinned bool       `bun:"pinned"`

	seen []string // what Changed reported, appended by the hooks
}

func (*Card) Short(*Ctx) (any, error) { return nil, nil }
func (*Card) Full(*Ctx) (any, error)  { return nil, nil }
func (*Card) Can(*Ctx, Action) error  { return nil }

// watch records the watched fields Changed reports as changed, with their stored values.
func (cd *Card) watch(hook string) {
	if old, ok := Changed(cd, &cd.Title); ok {
		cd.seen = append(cd.seen, fmt.Sprintf("%s title %q", hook, old))
	}
	if old, ok := Changed(cd, &cd.Tags); ok {
		cd.seen = append(cd.seen, fmt.Sprintf("%s tags %v", hook, old))
	}
	if old, ok := Changed(cd, &cd.DueAt); ok {
		cd.seen = append(cd.seen, fmt.Sprintf("%s due_at %v", hook, old != nil))
	}
}

func (cd *Card) BeforeSave(c *Ctx, op Action) error {
	cd.watch("before")
	return nil
}

func (cd *Card) AfterSave(c *Ctx, op Action) error {
	cd.watch("after")
	switch cd.Title {
	case "again":
		cd.Title = "nested"
		if err := c.Update(cd); err != nil {
			return err
		}
		cd.watch("outer")
	case "stray":
		Changed(cd, new(string))
	}
	return nil
}

func (cd *Card) BeforeDelete(c *Ctx) error {
	exists, err := c.DB().NewSelect().Model((*Card)(nil)).Where("ref = ?", cd.Ref).Exists(c.Context())
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("BeforeDelete runs after the delete")
	}
	if _, ok := Changed(cd, &cd.Title); ok {
		return errors.New("Changed reports a change in BeforeDelete")
	}
	if cd.Pinned {
		return Invalid("pinned")
	}
	return nil
}

func newCardApp(t *testing.T) *App {
	t.Helper()
	return newApp(t, nil, func(app *App) { Register[Card](app, "card") })
}

func TestChanged(t *testing.T) {
	app := newCardApp(t)
	c := system(app)
	cd := &Card{Title: "A"}
	step := func(name string, save func() error, want ...string) {
		t.Helper()
		cd.seen = nil
		if err := save(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(cd.seen, want) {
			t.Errorf("%s: seen %q, want %q", name, cd.seen, want)
		}
	}
	update := func() error { return c.Update(cd) }

	step("create", func() error { return c.Create(cd) }, `before title ""`, `after title ""`)

	cd.Title, cd.Tags = "B", []string{"x"}
	due := time.Now()
	cd.DueAt = &due
	step("update", update,
		`before title "A"`, `before tags []`, `before due_at false`,
		`after title "A"`, `after tags []`, `after due_at false`)

	step("unchanged update", update)

	cd.Title = "again"
	if old, ok := Changed(cd, &cd.Title); ok || old != "" {
		t.Errorf("outside a save: Changed = %q, %v", old, ok)
	}

	step("nested update", update,
		`before title "B"`, `after title "B"`,
		`before title "again"`, `after title "again"`,
		`outer title "B"`)
	if cd.Title != "nested" {
		t.Errorf("title = %q", cd.Title)
	}

	cd.Title = "stray"
	func() {
		defer func() {
			if p := recover(); p == nil || !strings.Contains(fmt.Sprint(p), "not a column of card") {
				t.Errorf("stray field: panic %v", p)
			}
		}()
		_ = c.Update(cd)
	}()
	if _, ok := Changed(cd, &cd.Title); ok {
		t.Error("after a panicking save: Changed reports a change")
	}
}

func TestBeforeDelete(t *testing.T) {
	app := newCardApp(t)
	c := system(app)
	count := func() int64 {
		t.Helper()
		n, err := app.DB().NewSelect().Model((*Card)(nil)).Count(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	cd := &Card{Title: "Keep", Pinned: true}
	if err := c.Create(cd); err != nil {
		t.Fatal(err)
	}
	var e *Error
	if err := c.Delete(cd); !errors.As(err, &e) || e.Message != "pinned" {
		t.Errorf("delete pinned err = %v", err)
	}
	if n := count(); n != 1 {
		t.Errorf("after a refused delete: %d cards", n)
	}
	cd.Pinned = false
	if err := c.Update(cd); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(cd); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Errorf("after delete: %d cards", n)
	}
}
