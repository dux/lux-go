package lux

import (
	"errors"
	"testing"

	"github.com/uptrace/bun"
)

type Chore struct {
	bun.BaseModel `bun:"table:chores"`
	Record
	Title    string `bun:"title"`
	Ord      int    `bun:"ord"`
	OwnerRef string `bun:"owner_ref"`
}

func (t *Chore) Short(*Ctx) (any, error) { return map[string]any{"ref": t.Ref}, nil }
func (t *Chore) Full(*Ctx) (any, error)  { return map[string]any{"ref": t.Ref}, nil }

func (t *Chore) Can(c *Ctx, a Action) error {
	if a == Read || c.UserRef() == t.OwnerRef {
		return nil
	}
	return Forbidden("not your chore")
}

func TestReorder(t *testing.T) {
	app := newApp(t, nil, func(app *App) { Register[Chore](app, "chore") })
	ann := createUser(t, app, "ann@example.com", "Ann")
	bob := createUser(t, app, "bob@example.com", "Bob")
	var refs []string
	for _, owner := range []*User{ann, ann, ann, bob} {
		card := &Chore{Title: "t", OwnerRef: owner.Ref}
		if err := system(app).Create(card); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, card.Ref)
	}
	ords := func() map[string]int {
		out := map[string]int{}
		var cards []*Chore
		if err := app.DB().NewSelect().Model(&cards).Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, card := range cards {
			out[card.Ref] = card.Ord
		}
		return out
	}

	if err := Reorder[Chore](as(app, ann), []string{refs[2], refs[0], refs[1]}, "ord"); err != nil {
		t.Fatal(err)
	}
	if got := ords(); got[refs[2]] != 0 || got[refs[0]] != 1 || got[refs[1]] != 2 {
		t.Errorf("order = %v", got)
	}

	// one row the caller may not update refuses the whole order
	err := Reorder[Chore](as(app, ann), []string{refs[1], refs[0], refs[3]}, "ord")
	var e *Error
	if !errors.As(err, &e) || e.Status != 403 {
		t.Fatalf("reorder with bob's chore = %v", err)
	}
	if got := ords(); got[refs[2]] != 0 || got[refs[0]] != 1 || got[refs[1]] != 2 {
		t.Errorf("refused order changed rows: %v", got)
	}
}
