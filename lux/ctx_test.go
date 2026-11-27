package lux

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func varApp(t *testing.T) (*App, *User) {
	t.Helper()
	views := writeViews(t, map[string]string{
		"layouts/t.html": `[{{.Content}}]`,
		"t/page.html":    `{{.Var.org}}|{{with .Var.current_user}}{{.Name}} {{.Email}}{{else}}guest{{end}}|{{.Var.title}}`,
		"t/broken.html":  `before {{.Nope}}`,
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Before(func(c *Ctx) error {
			c.Var["org"] = "acme"
			return nil
		})
		a.Before(func(c *Ctx) error {
			if c.R.Header.Get("X-Block") != "" {
				return Forbidden("blocked")
			}
			if c.R.Header.Get("X-Go") != "" {
				return c.Redirect("/elsewhere")
			}
			return nil
		})
		a.Get("/page", func(c *Ctx) error {
			c.Var["title"] = "<T>"
			return c.Render("t/page")
		})
		a.Get("/broken", func(c *Ctx) error { return c.Render("t/broken") })
		API(a, Spec{Name: "util/org", Public: true}, func(c *Ctx, _ struct{}) (any, error) {
			return c.Var["org"], nil
		})
	})
	return app, createUser(t, app, "ann@example.com", "Ann")
}

func get(app *App, path, as string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	if as != "" {
		req.Header.Set("Authorization", "Bearer "+as)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	return rec
}

func TestVarInTemplatesAndActions(t *testing.T) {
	app, _ := varApp(t)
	for _, tc := range []struct {
		name, as, want string
	}{
		{"guest", "", "[acme|guest|&lt;T&gt;]"},
		{"user", "ann@example.com", "[acme|Ann ann@example.com|&lt;T&gt;]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(app, "/page", tc.as)
			if rec.Code != 200 || rec.Body.String() != tc.want || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
				t.Errorf("page = %d %q %s", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
			}
		})
	}
	if status, body := call(t, app, "", "util/org", ""); status != 200 || body != `{"ok":true,"data":"acme"}` {
		t.Errorf("action = %d %s", status, body)
	}
	if rec := get(app, "/broken", ""); rec.Code != 500 || !strings.Contains(rec.Body.String(), "can't evaluate field Nope") || strings.Contains(rec.Body.String(), "before") {
		t.Errorf("broken template = %d %q, want a 500 with no partial page", rec.Code, rec.Body)
	}
}

func TestBeforeErrorAnswersTheRequest(t *testing.T) {
	app, _ := varApp(t)
	if rec := get(app, "/page", "", "X-Block", "1"); rec.Code != 403 || rec.Body.String() != "blocked\n" {
		t.Errorf("route = %d %q", rec.Code, rec.Body)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/util/org", nil)
	req.Header.Set("X-Block", "1")
	if status, body := do(app, req); status != 403 || errorOf(t, body)["message"] != "blocked" {
		t.Errorf("action = %d %s", status, body)
	}
}

func TestBeforeThatAnswersSkipsRouting(t *testing.T) {
	app, _ := varApp(t)
	rec := get(app, "/page", "", "X-Go", "1")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/elsewhere" || strings.Contains(rec.Body.String(), "acme|") {
		t.Errorf("route = %d %q %q", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
}

func TestVarIsSharedAndFollowsLogin(t *testing.T) {
	app, ann := varApp(t)
	c := app.NewCtx(t.Context())
	if _, ok := c.Var["current_user"]; ok || c.Var == nil {
		t.Fatalf("job ctx Var = %v", c.Var)
	}
	AsSystem(c).Var["a"] = 1
	AsUser(c, ann).Var["b"] = 2
	if err := Tx(c, func(c *Ctx) error { c.Var["c"] = 3; return nil }); err != nil {
		t.Fatal(err)
	}
	if c.Var["a"] != 1 || c.Var["b"] != 2 || c.Var["c"] != 3 {
		t.Errorf("copies do not share Var: %v", c.Var)
	}

	c.W, c.R = httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)
	if err := c.Login(ann); err != nil {
		t.Fatal(err)
	}
	if c.Var["current_user"] != Model(ann) {
		t.Errorf("after Login current_user = %v", c.Var["current_user"])
	}
	c.Logout()
	if v, ok := c.Var["current_user"]; !ok || v != nil {
		t.Errorf("after Logout current_user = %v, %v", v, ok)
	}
}

func TestSubdomain(t *testing.T) {
	app := &App{Config: &Config{Host: "http://lvh.me:3000"}}
	for host, want := range map[string]string{
		"acme.lvh.me:3000": "acme",
		"a.b.lvh.me":       "a.b",
		"ACME.LVH.ME.":     "acme",
		"lvh.me:3000":      "",
		"evil-lvh.me":      "",
		"other.test":       "",
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		if got := (&Ctx{App: app, R: req}).Subdomain(); got != want {
			t.Errorf("Subdomain() on %q = %q, want %q", host, got, want)
		}
	}
}

func TestHealthcheckSkipsBefore(t *testing.T) {
	app, _ := varApp(t)
	if rec := get(app, "/healthcheck", "", "X-Block", "1"); rec.Code != 200 || rec.Body.String() != "ok" {
		t.Errorf("GET /healthcheck = %d %q", rec.Code, rec.Body)
	}
	req := httptest.NewRequest(http.MethodHead, "/healthcheck", nil)
	req.Header.Set("X-Block", "1")
	if status, _ := do(app, req); status != 200 {
		t.Errorf("HEAD /healthcheck = %d", status)
	}
}

func TestSetUser(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Before(func(c *Ctx) error {
			if key, ok := strings.CutPrefix(c.R.Header.Get("Authorization"), "Key "); ok {
				u, err := FindBy[User](AsSystem(c), "email", key)
				if err != nil {
					return Unauthorized("bad key")
				}
				c.SetUser(u)
			}
			return nil
		})
	})
	createUser(t, app, "ann@example.com", "Ann")
	req := httptest.NewRequest(http.MethodPost, "/api/auth/me", nil)
	req.Header.Set("Authorization", "Key ann@example.com")
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	data, _ := decode(t, rec.Body.String())["data"].(map[string]any)
	if data["email"] != "ann@example.com" || rec.Header().Get("Set-Cookie") != "" {
		t.Errorf("me = %s, Set-Cookie %q", rec.Body, rec.Header().Get("Set-Cookie"))
	}
}

// An XHR (fez pjax) cannot follow a 302 to another origin, so it gets 409 with the Location and
// navigates the browser itself; same-origin redirects stay 302 for everyone.
func TestRedirectXHR(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/out", func(c *Ctx) error { return c.Redirect("https://auth.example.com/d:x") })
		a.Get("/in", func(c *Ctx) error { return c.Redirect("/elsewhere") })
	})
	for _, tc := range []struct {
		path string
		xhr  bool
		want int
	}{
		{"/out", false, http.StatusFound},
		{"/out", true, http.StatusConflict},
		{"/in", true, http.StatusFound},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://lvh.me"+tc.path, nil)
		if tc.xhr {
			req.Header.Set("X-Requested-With", "XMLHttpRequest")
		}
		res := authDo(app, req)
		if res.StatusCode != tc.want || res.Header.Get("Location") == "" {
			t.Errorf("%s xhr=%v: %d %q, want %d", tc.path, tc.xhr, res.StatusCode, res.Header.Get("Location"), tc.want)
		}
	}
}
