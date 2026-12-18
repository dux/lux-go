package lux

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dux/lux-go/lux/cache"
)

// profileArgs parses raw as the profile command does.
func profileArgs(t *testing.T, raw ...string) Args {
	t.Helper()
	a, _, err := parseArgs(profileCommand(), "profile", raw)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// testReport decodes a --json profile: devReport embeds a pointer JSON cannot fill.
type testReport struct {
	devRecord
	Cold *devRunSummary `json:"cold"`
	Note string         `json:"note"`
}

func TestSQLShape(t *testing.T) {
	cases := map[string]string{
		`SELECT "u"."ref" FROM "users" AS "u" WHERE ("u"."ref" = 'ab''c1') LIMIT 1`:  `SELECT "u"."ref" FROM "users" AS "u" WHERE ("u"."ref" = ?) LIMIT ?`,
		`SELECT * FROM t WHERE id IN ('a', 'b', 'c') AND n > 10.5 AND "col2" = x1`:   `SELECT * FROM t WHERE id IN (?...) AND n > ? AND "col2" = x1`,
		`SELECT * FROM t WHERE tags && ARRAY['x', 'y'] AND "weird""name" = 3`:        `SELECT * FROM t WHERE tags && ARRAY[?...] AND "weird""name" = ?`,
		`UPDATE t SET at = '2026-01-01 10:00:00+00:00'::timestamptz WHERE ref = 'r'`: `UPDATE t SET at = ?::timestamptz WHERE ref = ?`,
	}
	for in, want := range cases {
		if got := sqlShape(in); got != want {
			t.Errorf("sqlShape(%s)\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestProfile(t *testing.T) {
	var refs []string
	app := newApp(t, nil, func(a *App) {
		a.Get("/report", func(c *Ctx) error {
			for _, ref := range refs { // an N+1 by ref, outside the row cache
				var name string
				if err := c.DB().NewSelect().Model((*User)(nil)).Column("name").Where("ref = ?", ref).Scan(c.Context(), &name); err != nil {
					return err
				}
			}
			var n int
			for range 2 { // the same query twice
				if err := c.DB().NewRaw("SELECT count(*) FROM users").Scan(c.Context(), &n); err != nil {
					return err
				}
			}
			if _, err := Load[User](c, refs); err != nil { // row cache: misses cold, hits warm
				return err
			}
			_, err := cache.Fetch(c.Context(), c.App.Cache(), "report/n", time.Minute, func() (int, error) { return n, nil })
			if err != nil {
				return err
			}
			return c.Text(200, "ok")
		})
	})
	for _, email := range []string{"a@x.com", "b@x.com", "c@x.com"} {
		refs = append(refs, createUser(t, app, email, "N").Ref)
	}

	var out bytes.Buffer
	if err := runProfile(context.Background(), app, profileArgs(t, "/report", "--as", "a@x.com", "--json", "--explain"), &out); err != nil {
		t.Fatal(err)
	}
	var rep testReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if rep.Status != 200 || rep.User != "a@x.com" || rep.Cold == nil || rep.Cold.SQL <= rep.SQL || rep.Cold.Misses == 0 || len(rep.Queries) != rep.SQL {
		t.Fatalf("report = status %d user %q cold %+v warm sql %d", rep.Status, rep.User, rep.Cold, rep.SQL)
	}
	labels := map[string][]string{}
	for _, g := range rep.Groups {
		labels[g.Shape] = g.Labels
		if strings.HasPrefix(g.Example, "SELECT") && (g.Explain == nil || g.Explain.Error != "") {
			t.Errorf("SELECT shape not explained: %s %+v", g.Shape, g.Explain)
		}
	}
	byRef := `SELECT "user"."name" FROM "users" AS "user" WHERE (ref = ?)`
	if l := labels[byRef]; !slices.Contains(l, "n+1") || !slices.Contains(l, "by-ref") {
		t.Errorf("the N+1 by ref = %v, groups %v", l, labels)
	}
	if l := labels["SELECT count(*) FROM users"]; !slices.Contains(l, "dup") {
		t.Errorf("the repeated count = %v", l)
	}
	for shape, l := range labels {
		if slices.Contains(l, "miss") {
			t.Errorf("warm run still fills the row cache: %s", shape)
		}
	}
	kinds := map[string]devCacheStat{}
	for _, c := range rep.Cache {
		kinds[c.Kind] = c
	}
	if kinds["row"].Hits < 3 || kinds["row"].Misses != 0 || kinds["app"].Hits != 1 {
		t.Errorf("warm cache reads = %+v", rep.Cache)
	}

	out.Reset()
	if err := runProfile(context.Background(), app, profileArgs(t, "/report", "--as", "a@x.com"), &out); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, "GET /report  200") || !strings.Contains(text, "n+1 by-ref") || !strings.Contains(text, "(cold run: ") {
		t.Errorf("text report:\n%s", text)
	}
}

func TestProfileLabelsCacheFills(t *testing.T) {
	lines := []debugLine{
		{kind: "sql", text: `SELECT * FROM "users" AS "user" WHERE ("user"."ref" = 'a')`, at: "x.go:1", fill: "row"},
		{kind: "sql", text: `SELECT * FROM "users" AS "user" WHERE ("user"."ref" = 'b')`, at: "x.go:1"},
	}
	if g, q := buildSQL(lines[:1]); len(g) != 1 || !slices.Equal(g[0].Labels, []string{"miss"}) || g[0].Fill != "row" || !slices.Equal(q[0].Labels, []string{"miss"}) {
		t.Errorf("a row cache fill = %+v", g)
	}
	if g, _ := buildSQL(lines); len(g) != 1 || len(g[0].Labels) != 0 || g[0].Fill != "" {
		t.Errorf("a shape only partly filling the cache = %+v", g)
	}
}

func TestProfileRefusesWrites(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Post("/w", func(c *Ctx) error { return c.Text(200, "ok") })
	})
	var out bytes.Buffer
	if err := runProfile(context.Background(), app, profileArgs(t, "POST", "/w", `{"a":1}`, "--json"), &out); err != nil {
		t.Fatal(err)
	}
	var rep testReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.Cold != nil || rep.Note == "" || rep.Method != "POST" {
		t.Errorf("POST report = %+v %v", rep, err)
	}
	if err := runProfile(context.Background(), app, profileArgs(t, "no-slash"), &out); err == nil {
		t.Error("a target that is not a path is accepted")
	}
}
