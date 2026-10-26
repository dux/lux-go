package lux

import (
	"fmt"
	"testing"

	"github.com/uptrace/bun"
)

func TestGeneratedListPages(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	bob := createUser(t, app, "bob@example.com", "Bob")
	want := map[string]bool{}
	for i := range 5 {
		p := createProject(t, app, ann, fmt.Sprintf("P%d", i), ann)
		want[p.Ref] = true
	}
	createProject(t, app, bob, "Bob's", bob)

	seen := map[string]bool{}
	body := `{"limit":2}`
	for pages := 1; ; pages++ {
		status, res := call(t, app, "ann@example.com", "project/list", body)
		if status != 200 {
			t.Fatalf("list = %d %s", status, res)
		}
		data := decode(t, res)["data"].(map[string]any)
		items := data["items"].([]any)
		for _, item := range items {
			obj := item.(map[string]any)
			if seen[obj["ref"].(string)] {
				t.Fatalf("page %d repeats %v", pages, obj["ref"])
			}
			if _, full := obj["description"]; full || obj["owner"].(map[string]any)["name"] != "Ann" {
				t.Errorf("item is not a small export: %v", obj)
			}
			seen[obj["ref"].(string)] = true
		}
		if data["next"] == nil {
			if pages != 3 || len(items) != 1 {
				t.Errorf("last page %d has %d items, want page 3 with 1", pages, len(items))
			}
			break
		}
		if len(items) != 2 || pages > 3 {
			t.Fatalf("page %d has %d items", pages, len(items))
		}
		body = fmt.Sprintf(`{"limit":2,"cursor":%q}`, data["next"])
	}
	if len(seen) != len(want) {
		t.Errorf("listed %d projects, want %d", len(seen), len(want))
	}
	for ref := range want {
		if !seen[ref] {
			t.Errorf("project %s not listed", ref)
		}
	}

	if _, res := call(t, app, "bob@example.com", "project/list", ``); len(decode(t, res)["data"].(map[string]any)["items"].([]any)) != 1 {
		t.Errorf("bob's list = %s", res)
	}
	for _, tc := range []struct{ body, field, msg string }{
		{`{"limit":0}`, "limit", "must be between 1 and 100"},
		{`{"limit":101}`, "limit", "must be between 1 and 100"},
		{`{"cursor":"nope!"}`, "cursor", "is invalid"},
	} {
		status, res := call(t, app, "ann@example.com", "project/list", tc.body)
		if fields, _ := errorOf(t, res)["fields"].(map[string]any); status != 400 || fields[tc.field] != tc.msg {
			t.Errorf("%s = %d %s", tc.body, status, res)
		}
	}
}

func TestPageOrderNewestFirst(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	for i := range 3 {
		createProject(t, app, ann, fmt.Sprintf("P%d", i), ann)
	}
	c := as(app, ann)
	mine := func(q *bun.SelectQuery) *bun.SelectQuery { return q.Where("owner_ref = ?", ann.Ref) }
	first, next, err := Page[Project](c, 2, "", mine)
	if err != nil || len(first) != 2 || next == "" {
		t.Fatalf("first page = %d items, next %q, %v", len(first), next, err)
	}
	rest, last, err := Page[Project](c, 2, next, mine)
	if err != nil || len(rest) != 1 || last != "" {
		t.Fatalf("second page = %d items, next %q, %v", len(rest), last, err)
	}
	all := append(first, rest...)
	for i := 1; i < len(all); i++ {
		a, b := all[i-1].record(), all[i].record()
		if a.CreatedAt.Before(b.CreatedAt) || (a.CreatedAt.Equal(b.CreatedAt) && a.Ref < b.Ref) {
			t.Errorf("not newest first: %v before %v", a.CreatedAt, b.CreatedAt)
		}
	}
}
