package lux

import (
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
		if x := c.Export(p); x.err != nil { // caches the uncommitted export
			return x.err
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
	if _, ok := app.Cache().Get(exportKey("project", p.Ref, false)); ok {
		t.Error("export of a rolled back row is still cached")
	}
}

func TestTxCommitAndSavepoint(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	p := createProject(t, app, ann, "Alpha", ann)
	if got := exportJSON(t, as(app, ann).Export(p))["owner"].(map[string]any)["name"]; got != "Ann" {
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
	projects, err := Select[Project](system(app), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		names[p.Name] = true
	}
	if len(names) != 2 || !names["Alpha"] || !names["Kept"] {
		t.Errorf("projects after commit = %v, want Alpha and Kept", names)
	}
	if got := exportJSON(t, as(app, ann).Export(p))["owner"].(map[string]any)["name"]; got != "Ann Renamed" {
		t.Errorf("owner after commit = %v", got)
	}
}
