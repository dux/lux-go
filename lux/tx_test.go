package lux

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestTxRollbackLeavesNoRowsAndNoCache(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	boom := errors.New("boom")
	var p *Project
	err := Tx(as(app, ann), func(c *Ctx) error {
		p = &Project{Name: "Gone", OwnerRef: ann.Ref}
		if err := c.Create(p); err != nil {
			return err
		}
		if _, err := Find[Project](c, p.Ref); err != nil { // visible inside the transaction
			return err
		}
		if _, err := Load[Project](c, []string{p.Ref}); err != nil { // reads the uncommitted row
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	var e *Error
	if _, err := Find[Project](as(app, ann), p.Ref); !errors.As(err, &e) || e.Status != http.StatusNotFound {
		t.Errorf("rolled back project: err = %v", err)
	}
	if _, ok := app.RowCache().Get(rowKey("project", p.Ref)); ok {
		t.Error("a rolled back row is cached")
	}
}

func TestTxCommitAndSavepoint(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	p := createProject(t, app, ann, "Alpha", ann)
	if got := exportJSON(t)(p.Export(as(app, ann), false))["owner"].(map[string]any)["name"]; got != "Ann" {
		t.Fatalf("owner = %v", got)
	}
	boom := errors.New("boom")
	err := Tx(as(app, ann), func(c *Ctx) error {
		ann.Name = "Ann Renamed"
		if err := c.Update(ann); err != nil {
			return err
		}
		if err := c.Create(&Project{Name: "Kept", OwnerRef: ann.Ref}); err != nil {
			return err
		}
		inner := Tx(c, func(c *Ctx) error {
			if err := c.Create(&Project{Name: "Inner", OwnerRef: ann.Ref}); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(inner, boom) {
			t.Errorf("inner err = %v", inner)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	var projects []*Project
	err = app.DB().NewSelect().Model(&projects).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		names[p.Name] = true
	}
	if len(names) != 2 || !names["Alpha"] || !names["Kept"] {
		t.Errorf("projects after commit = %v, want Alpha and Kept", names)
	}
	if got := exportJSON(t)(p.Export(as(app, ann), false))["owner"].(map[string]any)["name"]; got != "Ann Renamed" {
		t.Errorf("owner after commit = %v", got)
	}
}

// A failed save inside lux.Tx rolls back its savepoint; when the caller goes on and the outer
// transaction commits, the object holds state that was never saved and must not get a fresh
// cache token, or a later Export would cache that state.
func TestSavepointRollbackGivesNoFreshToken(t *testing.T) {
	app := newApp(t, nil, registerNotes)
	c := system(app)
	n := &Note{Title: "Kept"}
	if err := c.Create(n); err != nil {
		t.Fatal(err)
	}
	loaded := n.record().epoch
	err := Tx(c, func(c *Ctx) error {
		n.Title = "fail after"
		if err := c.Update(n); err == nil {
			t.Error("update with failing AfterSave succeeded")
		}
		return nil // the caller ignores the failed update
	})
	if err != nil {
		t.Fatal(err)
	}
	if epoch := n.record().epoch; epoch != loaded {
		t.Errorf("epoch after a rolled back update = %d, want %d", epoch, loaded)
	}
}
