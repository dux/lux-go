package lux

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const testCSRF = "test-csrf-token"

// sessionCookie seals values into a session cookie the way a response does.
func sessionCookie(t *testing.T, app *App, values map[string]any) *http.Cookie {
	t.Helper()
	s := &Session{}
	for k, v := range values {
		s.Set(k, v)
	}
	rec := httptest.NewRecorder()
	app.writeSession(rec, httptest.NewRequest(http.MethodGet, "/", nil), s)
	c := cookieNamed(rec.Result(), app.Config.Auth.Cookie)
	if c == nil {
		t.Fatal("no session cookie")
	}
	return c
}

// loginCookie is a session logged in as ref at session_version ver, with CSRF token testCSRF.
func loginCookie(t *testing.T, app *App, ref string, ver int64) *http.Cookie {
	t.Helper()
	return sessionCookie(t, app, map[string]any{userKey: sessionUser{Ref: ref, Ver: ver}, csrfKey: testCSRF})
}

// sessionOf is the session a request carrying cookie reads.
func sessionOf(app *App, cookie *http.Cookie) *Session {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return app.openSession(req)
}

func TestSessionSeal(t *testing.T) {
	app := newApp(t, nil, nil)
	type pair struct{ A, B int }
	valid := sessionCookie(t, app, map[string]any{"name": "ann", "pair": pair{1, 2}})
	s := sessionOf(app, valid)
	var p pair
	if s.GetString("name") != "ann" || !s.Get("pair", &p) || p != (pair{1, 2}) || s.Get("missing", &p) {
		t.Errorf("round trip: name %q, pair %v", s.GetString("name"), p)
	}

	box, _ := base64.RawURLEncoding.DecodeString(valid.Value)
	box[len(box)/2] ^= 1
	tampered := base64.RawURLEncoding.EncodeToString(box)
	expired, err := app.seal(sealed{Exp: time.Now().Add(-time.Second).Unix(), Values: map[string]json.RawMessage{"name": []byte(`"ann"`)}})
	if err != nil {
		t.Fatal(err)
	}
	otherAEAD, _ := sessionAEAD("another-secret-another-secret-another")
	other := &App{Config: app.Config, aead: otherAEAD}
	foreign := sessionCookie(t, other, map[string]any{"name": "ann"})
	for name, value := range map[string]string{"tampered": tampered, "expired": expired, "other secret": foreign.Value, "garbage": "nope"} {
		s := sessionOf(app, &http.Cookie{Name: "lux_session", Value: value})
		if s.GetString("name") != "" || !s.cookie {
			t.Errorf("%s cookie: name %q, cookie %v", name, s.GetString("name"), s.cookie)
		}
	}
}

func TestSessionCookieWrite(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/set", func(c *Ctx) error {
			c.Session().Set("n", c.R.URL.Query().Get("n"))
			return nil // writes nothing: the cookie still goes out
		})
		a.Get("/get", func(c *Ctx) error { return c.Text(http.StatusOK, c.Session().GetString("n")) })
		a.Get("/clear", func(c *Ctx) error {
			c.Session().Clear()
			return c.Text(http.StatusOK, "cleared")
		})
	})
	visit := func(path string, cookie *http.Cookie, header ...string) *http.Response {
		req := authRequest(path, "acme.lvh.me:3000", nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		return authDo(app, req)
	}

	res := visit("/set?n=1", nil)
	c := cookieNamed(res, "lux_session")
	if res.StatusCode != 200 || c == nil || c.Path != "/" || !c.HttpOnly || c.Secure || c.SameSite != http.SameSiteLaxMode ||
		c.MaxAge != int((720*time.Hour).Seconds()) || c.Domain != "" {
		t.Fatalf("set: %d, cookie %+v", res.StatusCode, c)
	}
	res = visit("/get", c)
	if body := readBody(res); body != "1" || cookieNamed(res, "lux_session") != nil {
		t.Errorf("get = %q, cookie %v; want 1 and no Set-Cookie for an unchanged session", body, cookieNamed(res, "lux_session"))
	}
	if c := cookieNamed(visit("/clear", c), "lux_session"); c == nil || c.MaxAge >= 0 {
		t.Errorf("clear: cookie %+v, want deleted", c)
	}
	if c := cookieNamed(visit("/clear", nil), "lux_session"); c != nil {
		t.Errorf("clear without a cookie set %+v", c)
	}

	app.Config.Auth.CookieDomain = "lvh.me"
	if c := cookieNamed(visit("/set?n=2", nil, "X-Forwarded-Proto", "https"), "lux_session"); c == nil || c.Domain != "lvh.me" || !c.Secure {
		t.Errorf("cookie_domain over https: %+v", c)
	}
	// a host outside cookie_domain (a custom domain) gets a host-only cookie, the only kind a
	// browser stores there, and no extra deletion cookie
	req := authRequest("/set?n=2", "login.example.com", nil)
	var own []*http.Cookie
	for _, c := range authDo(app, req).Cookies() {
		if c.Name == "lux_session" {
			own = append(own, c)
		}
	}
	if len(own) != 1 || own[0].Domain != "" || own[0].MaxAge <= 0 {
		t.Errorf("cookie on a foreign host: %+v", own)
	}

	// an older host-only cookie comes first: the one that unseals is read, and every write also
	// deletes the host-only one, so it cannot shadow the session or outlive a logout
	split := func(res *http.Response) (domain, hostOnly *http.Cookie) {
		for _, c := range res.Cookies() {
			switch {
			case c.Name != "lux_session":
			case c.Domain == "":
				hostOnly = c
			default:
				domain = c
			}
		}
		return domain, hostOnly
	}
	domain, hostOnly := split(visit("/set?n=3", nil))
	if domain == nil || domain.MaxAge <= 0 || hostOnly == nil || hostOnly.MaxAge >= 0 {
		t.Fatalf("set with cookie_domain: domain %+v, host-only %+v", domain, hostOnly)
	}
	both := []*http.Cookie{{Name: "lux_session", Value: "stale"}, domain}
	if body := readBody(authDo(app, authRequest("/get", "acme.lvh.me:3000", both))); body != "3" {
		t.Errorf("get behind a stale host-only cookie = %q, want 3", body)
	}
	domain, hostOnly = split(authDo(app, authRequest("/clear", "acme.lvh.me:3000", both)))
	if domain == nil || domain.MaxAge >= 0 || hostOnly == nil || hostOnly.MaxAge >= 0 {
		t.Errorf("clear with cookie_domain: domain %+v, host-only %+v", domain, hostOnly)
	}
}

func readBody(res *http.Response) string {
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func TestLoginRotatesCSRFAndLogoutClears(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	c := app.NewCtx(t.Context())
	c.W, c.R = httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)
	guest := c.CSRF()
	if len(guest) != 43 || c.CSRF() != guest {
		t.Fatalf("csrf %q is not stable", guest)
	}
	if err := c.Login(ann); err != nil {
		t.Fatal(err)
	}
	var login sessionUser
	if c.CSRF() == guest || !c.Session().Get(userKey, &login) || login.Ref != ann.Ref || c.UserRef() != ann.Ref {
		t.Errorf("after Login: csrf %q (was %q), login %+v", c.CSRF(), guest, login)
	}
	AsSystem(c).Session().Set("locale", "hr")
	if c.Session().GetString("locale") != "hr" {
		t.Error("copies do not share the session")
	}
	c.Logout()
	if len(c.Session().values) != 0 || c.UserRef() != "" {
		t.Errorf("after Logout: session %v, user %q", c.Session().values, c.UserRef())
	}
}
