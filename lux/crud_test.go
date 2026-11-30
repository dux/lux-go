package lux

import (
	"testing"

	"github.com/uptrace/bun"
)

type Draft struct {
	bun.BaseModel `bun:"table:drafts"`
	Record
	Title     string `bun:"title"`
	IsDeleted bool   `bun:"is_deleted"`
}

func (d *Draft) Deleted() bool { return d.IsDeleted }

func (d *Draft) Short(c *Ctx) (any, error) {
	return map[string]any{"ref": d.Ref, "title": d.Title}, nil
}

func (d *Draft) Full(c *Ctx) (any, error) { return d.Short(c) }

func (d *Draft) Can(c *Ctx, a Action) error { return nil }

func TestGeneratedActionsSkipSoftDeleted(t *testing.T) {
	app := newApp(t, nil, func(app *App) { Register[Draft](app, "draft") })
	createUser(t, app, "ann@example.com", "Ann")
	live, gone := &Draft{Title: "live"}, &Draft{Title: "gone", IsDeleted: true}
	for _, d := range []*Draft{live, gone} {
		if err := system(app).Create(d); err != nil {
			t.Fatal(err)
		}
	}
	if status, res := call(t, app, "ann@example.com", "draft/show", `{"ref":"`+live.Ref+`"}`); status != 200 {
		t.Errorf("show live = %d %s", status, res)
	}
	for _, action := range []string{"show", "update", "delete"} {
		if status, res := call(t, app, "ann@example.com", "draft/"+action, `{"ref":"`+gone.Ref+`"}`); status != 404 {
			t.Errorf("%s soft-deleted = %d %s", action, status, res)
		}
	}
}
