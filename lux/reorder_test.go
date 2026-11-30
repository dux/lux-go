package lux

import (
	"errors"
	"testing"

	"github.com/uptrace/bun"
)

type Task struct {
	bun.BaseModel `bun:"table:tasks"`
	Record
	Title    string `bun:"title"`
	Ord      int    `bun:"ord"`
	OwnerRef string `bun:"owner_ref"`
}

func (t *Task) Short(*Ctx) (any, error) { return map[string]any{"ref": t.Ref}, nil }
func (t *Task) Full(*Ctx) (any, error)  { return map[string]any{"ref": t.Ref}, nil }

func (t *Task) Can(c *Ctx, a Action) error {
	if a == Read || c.UserRef() == t.OwnerRef {
		return nil
	}
	return Forbidden("not your task")
}

func TestReorder(t *testing.T) {
	app := newApp(t, nil, func(app *App) { Register[Task](app, "task") })
	ann := createUser(t, app, "ann@example.com", "Ann")
	bob := createUser(t, app, "bob@example.com", "Bob")
	var refs []string
	for _, owner := range []*User{ann, ann, ann, bob} {
		task := &Task{Title: "t", OwnerRef: owner.Ref}
		if err := system(app).Create(task); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, task.Ref)
	}
	ords := func() map[string]int {
		out := map[string]int{}
		var tasks []*Task
		if err := app.DB().NewSelect().Model(&tasks).Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			out[task.Ref] = task.Ord
		}
		return out
	}

	if err := Reorder[Task](as(app, ann), []string{refs[2], refs[0], refs[1]}, "ord"); err != nil {
		t.Fatal(err)
	}
	if got := ords(); got[refs[2]] != 0 || got[refs[0]] != 1 || got[refs[1]] != 2 {
		t.Errorf("order = %v", got)
	}

	// one row the caller may not update refuses the whole order
	err := Reorder[Task](as(app, ann), []string{refs[1], refs[0], refs[3]}, "ord")
	var e *Error
	if !errors.As(err, &e) || e.Status != 403 {
		t.Fatalf("reorder with bob's task = %v", err)
	}
	if got := ords(); got[refs[2]] != 0 || got[refs[0]] != 1 || got[refs[1]] != 2 {
		t.Errorf("refused order changed rows: %v", got)
	}
}
