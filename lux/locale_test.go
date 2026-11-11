package lux

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// localeApp has en and hr in the lux-fw file format; GET /t shows the locale, the routed path
// and the translations.
func localeApp(t *testing.T) (*App, string) {
	t.Helper()
	dir := writeViews(t, map[string]string{
		"auth/en.txt": "title: Sign in\nhello: Hi %{name}\nonly_en:  two spaces\n\nno colon here\nurl: https://x.test\r\n",
		"auth/hr.txt": "title: Prijava\nhello: Bok %{name}\n",
	})
	views := writeViews(t, map[string]string{
		"main/t.html": `{{.Locale}}|{{.Var.path}}|{{.T "auth.title"}}|{{.T "auth.hello" "name" "<Ana>"}}|{{.LocalePath "en"}}`,
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Config.Locale.Available = []string{"en", "hr"}
		a.Config.Locale.Dir = dir
		a.Get("/t", func(c *Ctx) error {
			c.Var["path"] = c.R.URL.Path
			return c.RenderIn("", "main/t")
		})
	})
	return app, dir
}

// Production answers the same from the files it reads at boot.
func TestT(t *testing.T) {
	app, _ := localeApp(t)
	c := app.NewCtx(context.Background())
	hr := app.NewCtx(context.Background())
	hr.locale = "hr"
	for _, env := range []string{"test", "production"} {
		app.Config.Env = env
		for _, tc := range []struct {
			name string
			c    *Ctx
			key  string
			args []any
			want string
		}{
			{"default locale", c, "auth.title", nil, "Sign in"},
			{"current locale", hr, "auth.title", nil, "Prijava"},
			{"interpolation", hr, "auth.hello", []any{"name", "Ana"}, "Bok Ana"},
			{"falls back to the default locale", hr, "auth.only_en", nil, " two spaces"},
			{"colon in the value", c, "auth.url", nil, "https://x.test"},
			{"missing", hr, "auth.nope", nil, "[auth.nope]"},
			{"missing namespace", c, "nope.title", nil, "[nope.title]"},
			{"not namespaced", c, "title", nil, "[title]"},
			{"fallback arg", hr, "auth.nope", []any{"fallback", "Hey %{name}", "name", "Jo"}, "Hey Jo"},
			{"fallback unused when found", c, "auth.title", []any{"fallback", "x"}, "Sign in"},
			{"unknown var stays", c, "auth.hello", []any{"who", "x"}, "Hi %{name}"},
		} {
			if got := tc.c.T(tc.key, tc.args...); got != tc.want {
				t.Errorf("%s %s: T(%q, %v) = %q, want %q", env, tc.name, tc.key, tc.args, got, tc.want)
			}
		}
	}
}

// Development re-reads a changed file; production reads every file once, so a file first used
// after it changed still answers the boot version.
func TestTReloadsInDevelopment(t *testing.T) {
	app, dir := localeApp(t)
	c := app.NewCtx(context.Background())
	hr := app.NewCtx(context.Background())
	hr.locale = "hr"
	write := func(name, body string, at time.Time) {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.T("auth.title"); got != "Sign in" {
		t.Fatalf("first read = %q", got)
	}
	write("auth/en.txt", "title: Log in\n", time.Now().Add(time.Hour))
	if got := c.T("auth.title"); got != "Log in" {
		t.Errorf("after the edit = %q", got)
	}
	app.Config.Env = "production"
	if got := c.T("auth.title"); got != "Log in" {
		t.Fatalf("production first read = %q", got)
	}
	write("auth/en.txt", "title: Enter\n", time.Now().Add(2*time.Hour))
	write("auth/hr.txt", "title: Ulaz\n", time.Now().Add(2*time.Hour))
	if got := c.T("auth.title"); got != "Log in" {
		t.Errorf("production reread the file: %q", got)
	}
	if got := hr.T("auth.title"); got != "Prijava" {
		t.Errorf("production read hr.txt after boot: %q", got)
	}
}

// localeGet requests path with cookies and returns the body and the cookies to send next.
func localeGet(t *testing.T, app *App, path string, cookies []*http.Cookie) (int, string, []*http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if set := rec.Result().Cookies(); len(set) > 0 {
		cookies = set
	}
	return rec.Code, rec.Body.String(), cookies
}

func TestLocaleDetection(t *testing.T) {
	app, _ := localeApp(t)
	var jar []*http.Cookie
	for _, tc := range []struct {
		path string
		code int
		want string
	}{
		{"/t", 200, "en|/t|Sign in|Hi &lt;Ana&gt;|/en/t"},
		{"/hr/t?x=1", 200, "hr|/t|Prijava|Bok &lt;Ana&gt;|/en/t?x=1"},
		{"/t", 200, "hr|/t|Prijava|Bok &lt;Ana&gt;|/en/t"}, // remembered in the session
		{"/de/t", 404, ""}, // not an available locale
		{"/hrt", 404, ""},
		{"/en/t", 200, "en|/t|Sign in|Hi &lt;Ana&gt;|/en/t"},
		{"/t", 200, "en|/t|Sign in|Hi &lt;Ana&gt;|/en/t"},
	} {
		code, body, cookies := localeGet(t, app, tc.path, jar)
		jar = cookies
		if code != tc.code || tc.code == 200 && body != tc.want {
			t.Errorf("%s = %d %q, want %d %q", tc.path, code, body, tc.code, tc.want)
		}
	}
	if code, body, _ := localeGet(t, app, "/hr/t", nil); code != 200 || !strings.HasPrefix(body, "hr|/t|") {
		t.Errorf("/hr/t without a session = %d %q", code, body)
	}
}

func TestLocaleOff(t *testing.T) {
	app, _ := localeApp(t)
	app.Config.Locale.Available = nil
	if code, _, _ := localeGet(t, app, "/hr/t", nil); code != 404 {
		t.Errorf("/hr/t with locales off = %d, want 404", code)
	}
	if code, body, _ := localeGet(t, app, "/t", nil); code != 200 || body != "en|/t|Sign in|Hi &lt;Ana&gt;|/en/t" {
		t.Errorf("/t with locales off = %d %q", code, body)
	}
}

func TestLocaleConfig(t *testing.T) {
	if _, err := loadTest(t, "test", baseYAML+"  locale:\n    available: [hr, de]\n"); err == nil || !strings.Contains(err.Error(), `locale.default "en" must be one of locale.available`) {
		t.Errorf("default outside available = %v", err)
	}
}
