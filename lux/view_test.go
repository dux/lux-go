package lux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeViews writes files (path relative to the views dir -> source) into a temp views dir.
func writeViews(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func viewApp(t *testing.T) (*App, string) {
	t.Helper()
	views := writeViews(t, map[string]string{
		"layouts/main.haml": "%main= .Content",
		"main/h.haml":       "%h1= .Var.title",
		"main/m.md":         "# {{.Var.title}}\n\n<script>alert(1)</script>\n",
		"main/dup.html":     "dup",
		"main/dup.md":       "dup",
		"nolayout/x.html":   "x",
		"main/bad.haml":     "%h1 ok\n%p= .Nope",
		"main/badhtml.html": "<h1>ok</h1>\n<p>{{.Nope}}</p>",
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Before(func(c *Ctx) error {
			c.Var["title"] = "<T>"
			return nil
		})
		a.Get("/v/{name...}", func(c *Ctx) error { return c.Render(c.Param("name")) })
	})
	return app, views
}

func TestRender(t *testing.T) {
	app, _ := viewApp(t)
	rec := get(app, "/v/main/h", "")
	if body := strings.ReplaceAll(rec.Body.String(), "\n", ""); rec.Code != 200 || body != "<main><h1>&lt;T&gt;</h1></main>" {
		t.Errorf("haml page = %d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	rec = get(app, "/v/main/m", "")
	if body := rec.Body.String(); rec.Code != 200 || !strings.Contains(body, "<main><h1>&lt;T&gt;</h1>") || strings.Contains(body, "<script>") {
		t.Errorf("markdown page = %d %q", rec.Code, body)
	}
}

func TestRenderErrors(t *testing.T) {
	app, _ := viewApp(t)
	for _, tc := range []struct{ name, want string }{
		{"main/dup", "view main/dup is ambiguous"},
		{"main/nope", "view main/nope not found, looked for"},
		{"main/h.haml", `view "main/h.haml" must be <layout>/<path> with no extension`},
		{"nolayout/x", "view layouts/nolayout not found"},
	} {
		if rec := get(app, "/v/"+tc.name, ""); rec.Code != 500 || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s = %d %q, want a 500 with %q", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
}

// The dev page names the broken template: file and line for .html, only the file for .haml,
// whose compiled source is a single line.
func TestRenderErrorPageNamesTheTemplate(t *testing.T) {
	app, _ := viewApp(t)
	if body := get(app, "/v/main/bad", "", "Accept", "text/html").Body.String(); !strings.Contains(body, "main/bad.haml</code>") || strings.Contains(body, `class="src"`) {
		t.Errorf("haml error page = %q", body)
	}
	body := get(app, "/v/main/badhtml", "", "Accept", "text/html").Body.String()
	if !strings.Contains(body, "main/badhtml.html:2</code>") || !strings.Contains(body, `<span class="hit"><i>2</i>&lt;p&gt;{{.Nope}}&lt;/p&gt;</span>`) {
		t.Errorf("html error page = %q", body)
	}
}

func TestRenderCachesInProduction(t *testing.T) {
	app, views := viewApp(t)
	app.Config.Env = "production"
	if rec := get(app, "/v/main/h", ""); !strings.Contains(rec.Body.String(), "<h1>") {
		t.Fatalf("first render = %d %q", rec.Code, rec.Body)
	}
	if err := os.WriteFile(filepath.Join(views, "main/h.haml"), []byte("%h2 x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := get(app, "/v/main/h", ""); !strings.Contains(rec.Body.String(), "<h1>") {
		t.Errorf("production render reread the file: %d %q", rec.Code, rec.Body)
	}
}
