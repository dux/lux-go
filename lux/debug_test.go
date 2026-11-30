package lux

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

func TestDebugLog(t *testing.T) {
	views := writeViews(t, map[string]string{
		"layouts/main.haml": "%main= .Content",
		"main/list.haml":    "- range .Var.items\n  = partial \"shared/item\" .",
		"shared/item.html":  "<i>{{.}}</i>",
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Get("/list", func(c *Ctx) error {
			var n int
			if err := c.DB().NewRaw("SELECT 1").Scan(c.Context(), &n); err != nil {
				return err
			}
			c.Var["items"] = []string{"a", "b", "c"}
			return c.Render("main/list")
		})
	})
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)

	get(app, "/list", "")
	if out.Len() != 0 {
		t.Fatalf("verbose log off, got %q", out.String())
	}

	app.SetDebug(true)
	defer app.SetDebug(false)
	get(app, "/list", "")
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	want := []string{"sql", "SELECT 1", "main/list.haml", "shared/item.html", "x3", "layouts/main.haml"}
	got := strings.Join(lines, "\n")
	if len(lines) != 4 {
		t.Fatalf("want sql, page, folded partial and layout lines, got:\n%s", got)
	}
	pos := 0
	for _, w := range want {
		i := strings.Index(got[pos:], w)
		if i < 0 {
			t.Fatalf("missing %q in order, got:\n%s", w, got)
		}
		pos += i
	}
}
