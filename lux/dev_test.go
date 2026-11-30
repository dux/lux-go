package lux

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func devApp(t *testing.T) *App {
	t.Helper()
	views := writeViews(t, map[string]string{
		"layouts/main.html": "<html><body>{{.Content}}</body></html>",
		"main/home.haml":    "%h1 Home\n= partial \"shared/x\" .Var.x",
		"shared/x.html":     "<i>{{.}}</i>",
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Get("/home", func(c *Ctx) error {
			c.Var["x"] = "x"
			return c.Render("main/home")
		})
	})
	app.Config.Env = "development"
	return app
}

func loopback(method, path string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	return req
}

func TestDevMenu(t *testing.T) {
	app := devApp(t)
	createUser(t, app, "ana@example.com", "Ana Friend")
	createUser(t, app, "bob@example.com", "Bob")

	rec := get(app, "/home", "ana@example.com")
	id := rec.Header().Get(devHeader)
	if id == "" || !strings.HasSuffix(rec.Body.String(), `data-request="`+id+`" defer></script></body></html>`) {
		t.Fatalf("page: id %q, body %q", id, rec.Body)
	}

	code, body := do(app, loopback("GET", devPrefix+"requests/"+id))
	if code != 200 {
		t.Fatalf("request record = %d %s", code, body)
	}
	got := decode(t, body)["data"].(map[string]any)["request"].(map[string]any)
	var files []string
	for _, v := range got["views"].([]any) {
		files = append(files, v.(map[string]any)["file"].(string))
	}
	if got["user"] != "ana@example.com" || got["sql"].(float64) < 1 || len(files) != 3 ||
		!strings.HasSuffix(files[0], "main/home.haml") || !strings.HasSuffix(files[1], "shared/x.html") || !strings.HasSuffix(files[2], "layouts/main.html") {
		t.Errorf("request record = %v", got)
	}

	if queries, _ := got["queries"].([]any); len(queries) != int(got["sql"].(float64)) || queries[0].(map[string]any)["at"] == "" {
		t.Errorf("queries = %v", got["queries"])
	}
	if _, md := do(app, loopback("GET", devPrefix+"requests/"+id+"?format=md")); !strings.Contains(md, "### Queries in run order\n\n#1 ") {
		t.Errorf("md report:\n%s", md)
	}

	if _, body := do(app, loopback("GET", devPrefix+"users?q=friend")); !strings.Contains(body, "ana@example.com") || strings.Contains(body, "bob@example.com") {
		t.Errorf("users?q=friend = %s", body)
	}
	if code, _ := do(app, httptest.NewRequest("GET", devPrefix+"users", nil)); code != 404 {
		t.Errorf("users from outside loopback = %d", code)
	}

	for to, want := range map[string]string{"/home?a=1": "/home?a=1", "//evil.com": "/"} {
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, loopback("GET", devPrefix+"logout?to="+to))
		if rec.Code != 302 || rec.Header().Get("Location") != want {
			t.Errorf("logout to %s = %d %s", to, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestDevMenuOffInTests(t *testing.T) {
	app := devApp(t)
	app.Config.Env = "test"
	rec := get(app, "/home", "")
	if rec.Header().Get(devHeader) != "" || strings.Contains(rec.Body.String(), "dev.js") {
		t.Errorf("test env got the dev menu: %q", rec.Body)
	}
}

func TestDebugSwitch(t *testing.T) {
	app := devApp(t)
	if _, body := do(app, httptest.NewRequest("POST", devPrefix+"debug?on=1", nil)); app.Debug() {
		t.Fatalf("a request from outside loopback turned it on: %s", body)
	}
	if code, body := do(app, loopback("POST", devPrefix+"debug?on=1")); code != 200 || !app.Debug() || !strings.Contains(body, `"on":true`) {
		t.Fatalf("on = %d %s", code, body)
	}
	if code, body := do(app, loopback("POST", devPrefix+"debug")); code != 200 || app.Debug() {
		t.Fatalf("flip = %d %s", code, body)
	}
}
