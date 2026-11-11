package lux

import (
	"context"
	"html/template"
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
		"layouts/bare.html": `<body data-x="{{shout "l"}}">{{.Content}}</body>`,
		"layouts/md.md":     "# {{.Content}}",
		"main/cards.haml":   "= shout \"p\"\n= partial \"shared/card\" .Var.title",
		"shared/card.haml":  ".card\n  %b= shout .\n  = partial \"shared/inner\" .",
		"shared/inner.html": "<i>{{.}}</i>",
		"shared/note.md":    "**{{.}}**",
		"main/note.html":    `{{partial "shared/note" .Var.title}}`,
		"main/missing.html": `{{partial "shared/missing" .}}`,
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Funcs(template.FuncMap{"shout": func(s string) string { return s + "!" }})
		a.Before(func(c *Ctx) error {
			c.Var["title"] = "<T>"
			return nil
		})
		a.Get("/v/{name...}", func(c *Ctx) error { return c.Render(c.Param("name")) })
		a.Get("/in/{layout}/{name...}", func(c *Ctx) error {
			layout := c.Param("layout")
			if layout == "-" {
				layout = ""
			}
			return c.RenderIn(layout, c.Param("name"))
		})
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
		{"main/h.haml", `view "main/h.haml" must be <dir>/<name> with no extension`},
		{"nolayout/x", "view layouts/nolayout not found"},
		{"main/missing", "view shared/missing not found"},
	} {
		if rec := get(app, "/v/"+tc.name, ""); rec.Code != 500 || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s = %d %q, want a 500 with %q", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
}

// Funcs reach pages, layouts and partials; partials nest and may be markdown.
func TestRenderInAndPartials(t *testing.T) {
	app, _ := viewApp(t)
	card := `p! <div class="card"><b>&lt;T&gt;!</b><i>&lt;T&gt;</i></div>`
	for _, tc := range []struct{ path, want string }{
		{"/in/-/main/cards", card},
		{"/in/bare/main/cards", `<body data-x="l!">` + card + `</body>`},
		{"/in/main/main/h", "<main><h1>&lt;T&gt;</h1></main>"},
		{"/in/-/main/note", "<p><strong>&lt;T&gt;</strong></p>\n"},
	} {
		if rec := get(app, tc.path, ""); rec.Code != 200 || rec.Body.String() != tc.want {
			t.Errorf("%s = %d %q, want %q", tc.path, rec.Code, rec.Body, tc.want)
		}
	}
	if rec := get(app, "/in/md/main/h", ""); rec.Code != 500 || !strings.Contains(rec.Body.String(), "layout md must be .html or .haml") {
		t.Errorf("markdown layout = %d %q", rec.Code, rec.Body)
	}
}

func TestRenderStringOutsideARequest(t *testing.T) {
	app, _ := viewApp(t)
	c := app.NewCtx(context.Background())
	c.Var["title"] = "Ana"
	got, err := c.RenderString("bare", "main/cards")
	if want := `<body data-x="l!">p! <div class="card"><b>Ana!</b><i>Ana</i></div></body>`; err != nil || got != want {
		t.Errorf("RenderString = %q, %v; want %q", got, err, want)
	}
	if _, err := c.RenderString("", "main/nope"); err == nil || !strings.Contains(err.Error(), "view main/nope not found") {
		t.Errorf("missing view = %v", err)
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

// Production parses every view once: a view first rendered after its file changed renders the
// boot version, and a file added later is not found.
func TestRenderLoadsViewsOnceInProduction(t *testing.T) {
	views := writeViews(t, map[string]string{
		"layouts/main.haml": "%main= .Content",
		"main/a.haml":       "%h1 a",
		"main/b.html":       "<h1>b</h1>",
		"main/notes.txt":    "{{if}}",
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Get("/v/{name...}", func(c *Ctx) error { return c.Render(c.Param("name")) })
	})
	app.Config.Env = "production"
	if rec := get(app, "/v/main/a", ""); !strings.Contains(rec.Body.String(), "<h1>a</h1>") {
		t.Fatalf("first render = %d %q", rec.Code, rec.Body)
	}
	for name, src := range map[string]string{"main/a.haml": "%h2 x", "main/b.html": "<h2>x</h2>", "main/c.html": "c"} {
		if err := os.WriteFile(filepath.Join(views, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a", "b"} {
		if rec := get(app, "/v/main/"+name, ""); !strings.Contains(rec.Body.String(), "<h1>"+name+"</h1>") {
			t.Errorf("production render of main/%s read the file: %d %q", name, rec.Code, rec.Body)
		}
	}
	if _, err := app.NewCtx(context.Background()).RenderString("", "main/c"); err == nil || !strings.Contains(err.Error(), "view main/c not found") {
		t.Errorf("view added after boot = %v", err)
	}
}

// A view that does not parse or is ambiguous fails the production load, so Run refuses to boot.
func TestLoadFilesRefusesABrokenView(t *testing.T) {
	for want, files := range map[string]map[string]string{
		"main/bad.html:1":            {"main/ok.html": "ok", "main/bad.html": "{{if}}"},
		"view main/dup is ambiguous": {"main/ok.html": "ok", "main/dup.html": "a", "main/dup.md": "b"},
	} {
		views := writeViews(t, files)
		app := newApp(t, nil, func(a *App) { a.Config.Views = views })
		app.Config.Env = "production"
		if err := app.loadFiles(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("loadFiles = %v, want %q", err, want)
		}
	}
}
