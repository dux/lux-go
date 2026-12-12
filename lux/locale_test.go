package lux

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// localeApp has en as a .txt and hr as a .yaml file; GET /t shows the locale, the routed path and
// the translations.
func localeApp(t *testing.T) *App {
	t.Helper()
	dir := writeViews(t, map[string]string{
		"auth/en.txt":  "title Sign in\nhello Hi %{name}\nonly_en English\nraw <b>%{name}</b>\n",
		"auth/hr.yaml": "title: Prijava\nhello: Bok %{name}\n",
		"admin/en.txt": "title Admin\n",
	})
	views := writeViews(t, map[string]string{
		"main/t.html": `{{.Locale}}|{{.Var.path}}|{{.T "auth.title"}}|{{.T "auth.hello" "name" "<Ana>"}}|{{.LocalePath "en"}}`,
	})
	return newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Config.Locale.Available = []string{"en", "hr"}
		a.Config.Locale.Dir = dir
		a.Config.Locale.Client = []string{"auth"}
		a.Get("/t", func(c *Ctx) error {
			c.Var["path"] = c.R.URL.Path
			return c.RenderIn("", "main/t")
		})
	})
}

// c.T translates in the request's locale and falls back to the default; the lookup rules are
// tested in lux/locale.
func TestT(t *testing.T) {
	app := localeApp(t)
	c := app.NewCtx(context.Background())
	hr := app.NewCtx(context.Background())
	hr.locale = "hr"
	for _, tc := range []struct {
		c    *Ctx
		key  string
		args []any
		want string
	}{
		{c, "auth.title", nil, "Sign in"},
		{hr, "auth.hello", []any{"name", "Ana"}, "Bok Ana"},
		{hr, "auth.only_en", nil, "English"},
		{hr, "auth.nope", nil, "[auth.nope]"},
	} {
		if got := tc.c.T(tc.key, tc.args...); got != tc.want {
			t.Errorf("%s: T(%q, %v) = %q, want %q", tc.c.Locale(), tc.key, tc.args, got, tc.want)
		}
	}
	// TRaw keeps the translation's markup and escapes the args, not the fallback
	if got, want := c.TRaw("auth.raw", "name", "<Ana>"), template.HTML("<b>&lt;Ana&gt;</b>"); got != want {
		t.Errorf("TRaw = %q, want %q", got, want)
	}
	if got, want := c.TRaw("auth.nope", "fallback", "<i>%{name}</i>", "name", "&"), template.HTML("<i>&amp;</i>"); got != want {
		t.Errorf("TRaw with fallback = %q, want %q", got, want)
	}
}

// A locale file that does not parse fails the production load, so Run refuses to boot.
func TestLoadFilesRefusesABrokenLocale(t *testing.T) {
	dir := writeViews(t, map[string]string{"auth/en.yaml": "title: [\n"})
	app := newApp(t, nil, func(a *App) { a.Config.Locale.Dir = dir })
	app.Config.Env = "production"
	if err := app.loadFiles(); err == nil || !strings.Contains(err.Error(), "auth/en.yaml") {
		t.Errorf("loadFiles = %v, want an error naming auth/en.yaml", err)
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
	app := localeApp(t)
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
	app := localeApp(t)
	app.Config.Locale.Available = nil
	if code, _, _ := localeGet(t, app, "/hr/t", nil); code != 404 {
		t.Errorf("/hr/t with locales off = %d, want 404", code)
	}
	if code, body, _ := localeGet(t, app, "/t", nil); code != 200 || body != "en|/t|Sign in|Hi &lt;Ana&gt;|/en/t" {
		t.Errorf("/t with locales off = %d %q", code, body)
	}
}

// GET /_lux_/locale/<topic>/<lang>.json is the topic in lang over the default language, revalidated
// by its ETag.
func TestServeLocale(t *testing.T) {
	app := localeApp(t)
	get := func(path, etag string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := get("/_lux_/locale/auth/hr.json", "")
	if want := `{"hello":"Bok %{name}","only_en":"English","raw":"<b>%{name}</b>","title":"Prijava"}`; rec.Code != 200 || rec.Body.String() != want {
		t.Fatalf("hr = %d %q, want %q", rec.Code, rec.Body.String(), want)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("hr headers = %v", rec.Header())
	}
	if rec := get("/_lux_/locale/auth/hr.json", etag); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Errorf("revalidated = %d %q, want 304", rec.Code, rec.Body.String())
	}
	if rec := get("/_lux_/locale/auth/en.json", etag); rec.Code != 200 || rec.Header().Get("ETag") == etag {
		t.Errorf("en with hr's ETag = %d, ETag %q", rec.Code, rec.Header().Get("ETag"))
	}
	// admin has files but is not in locale.client
	for _, path := range []string{"/_lux_/locale/auth/de.json", "/_lux_/locale/auth/hr", "/_lux_/locale/admin/en.json", "/_lux_/locale/nope/en.json", "/_lux_/locale/auth/..%2Fauth%2Fen.json"} {
		if rec := get(path, ""); rec.Code != 404 {
			t.Errorf("%s = %d, want 404", path, rec.Code)
		}
	}
	off := localeApp(t)
	off.Config.Locale.Client = nil
	req := httptest.NewRequest(http.MethodGet, "/_lux_/locale/auth/en.json", nil)
	rec = httptest.NewRecorder()
	off.Handler().ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Errorf("without locale.client = %d, want 404", rec.Code)
	}
}

func TestLocaleConfig(t *testing.T) {
	if _, err := loadTest(t, "test", baseYAML+"  locale:\n    available: [hr, de]\n"); err == nil || !strings.Contains(err.Error(), `locale.default "en" must be one of locale.available`) {
		t.Errorf("default outside available = %v", err)
	}
}
