package lux

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func authRequest(target, host string, cookies []*http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = host
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

func authDo(app *App, req *http.Request) *http.Response {
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	return rec.Result()
}

func cookieNamed(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// start begins a sign-in and returns the state and the session cookie holding the challenge.
func start(t *testing.T, app *App, host string, cookies []*http.Cookie) (string, *http.Cookie) {
	t.Helper()
	res := authDo(app, authRequest("/authcog?redirect_to=/dash", host, cookies))
	if res.StatusCode != http.StatusFound {
		t.Fatalf("start status = %d", res.StatusCode)
	}
	loc, _ := url.Parse(res.Header.Get("Location"))
	return loc.Query().Get("state"), cookieNamed(res, "lux_session")
}

func TestAuthStart(t *testing.T) {
	app := newApp(t, nil, nil)
	res := authDo(app, authRequest("/authcog", "app.lvh.me:3000", nil))
	loc := res.Header.Get("Location")
	if res.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "https://auth.authcog.com/d:app.lvh.me/p:3000/s:http?state=") {
		t.Errorf("start = %d %q", res.StatusCode, loc)
	}
	if c := cookieNamed(res, "lux_session"); c == nil || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("session cookie = %+v", c)
	}

	for _, host := range []string{"evil.test", "lvh.me.evil.test:3000", "xlvh.me"} {
		if res := authDo(app, authRequest("/authcog", host, nil)); res.StatusCode != http.StatusBadRequest {
			t.Errorf("host %s: status %d, want 400", host, res.StatusCode)
		}
	}

	app.Config.Auth.Realm = "http://auth.lvh.me:3000"
	res = authDo(app, authRequest("/authcog", "app.lvh.me:3000", nil))
	if loc := res.Header.Get("Location"); !strings.HasPrefix(loc, "http://auth.lvh.me:3000/d:app.lvh.me/p:3000/s:http?state=") {
		t.Errorf("realm URL start = %q", loc)
	}
}

func TestRealmURL(t *testing.T) {
	q := url.Values{"user": {"h"}}
	for realm, want := range map[string]string{
		"auth.authcog.com":         "https://auth.authcog.com/d:lvh.me?user=h",
		"auth.lvh.me:3000":         "https://auth.lvh.me:3000/d:lvh.me?user=h",
		"http://auth.lvh.me:3000":  "http://auth.lvh.me:3000/d:lvh.me?user=h",
		"https://auth.authcog.com": "https://auth.authcog.com/d:lvh.me?user=h",
	} {
		if got := RealmURL(realm, "/d:lvh.me", q); got != want {
			t.Errorf("realmURL(%q) = %q, want %q", realm, got, want)
		}
	}

	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"email":"ann@example.com","name":"Ann"}`))
	}))
	defer srv.Close()
	p, err := exchangeProfile(t.Context(), srv.URL, "/d:lvh.me/p:3000/s:http", "hash1")
	if err != nil || p.Email != "ann@example.com" || got != "/d:lvh.me/p:3000/s:http?user=hash1" {
		t.Errorf("exchange over http = %+v, %v, request %q", p, err, got)
	}
}

func TestAuthPathOff(t *testing.T) {
	app := newApp(t, nil, nil)
	app.Config.Auth.Path = ""
	if res := authDo(app, authRequest("/authcog", "lvh.me:3000", nil)); res.StatusCode != http.StatusNotFound {
		t.Errorf("GET /authcog with auth.path off = %d, want 404", res.StatusCode)
	}
}

func TestAuthCallback(t *testing.T) {
	app := newApp(t, nil, nil)
	var exchanged []string
	app.Exchange = func(_ context.Context, realm, dest, callback string) (Profile, error) {
		exchanged = append(exchanged, realm+dest+"?user="+callback)
		return Profile{Email: " Ann@Example.com ", Name: "Ann", Avatar: "https://img/ann.png"}, nil
	}
	const host = "lvh.me:3000"
	state1, cookie := start(t, app, host, nil)
	state2, cookie := start(t, app, host, []*http.Cookie{cookie})

	// a wrong state is refused and keeps the pending challenges
	res := authDo(app, authRequest("/authcog?callback=h&state=wrong", host, []*http.Cookie{cookie}))
	if res.StatusCode != http.StatusBadRequest || cookieNamed(res, "lux_session") != nil {
		t.Fatalf("wrong state: %d, cookie %v", res.StatusCode, cookieNamed(res, "lux_session"))
	}

	res = authDo(app, authRequest("/authcog?callback=hash1&state="+url.QueryEscape(state1), host, []*http.Cookie{cookie}))
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/dash" {
		t.Fatalf("callback = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if len(exchanged) != 1 || exchanged[0] != "auth.authcog.com/d:lvh.me/p:3000/s:http?user=hash1" {
		t.Errorf("exchange = %v", exchanged)
	}
	sess := cookieNamed(res, "lux_session")
	var users []*User
	err := app.DB().NewSelect().Model(&users).Where("email = ?", "ann@example.com").Scan(context.Background())
	if err != nil || len(users) != 1 || users[0].Name != "Ann" || users[0].Avatar != "https://img/ann.png" {
		t.Fatalf("user = %+v, %v", users, err)
	}
	var login sessionUser
	if !sessionOf(app, sess).Get(userKey, &login) || login.Ref != users[0].Ref {
		t.Errorf("session ref = %q, want %q", login.Ref, users[0].Ref)
	}

	// the spent challenge is gone, the other one still works
	cookie = sess
	if res := authDo(app, authRequest("/authcog?callback=hash1&state="+url.QueryEscape(state1), host, []*http.Cookie{cookie})); res.StatusCode != http.StatusBadRequest {
		t.Errorf("replayed state: %d, want 400", res.StatusCode)
	}
	if res := authDo(app, authRequest("/authcog?callback=hash2&state="+url.QueryEscape(state2), host, []*http.Cookie{cookie})); res.StatusCode != http.StatusSeeOther {
		t.Errorf("second challenge: %d, want 303", res.StatusCode)
	}
	if n, _ := app.DB().NewSelect().Model((*User)(nil)).Count(context.Background()); n != 1 {
		t.Errorf("users after second sign-in = %d, want 1", n)
	}

	// a challenge started on one host cannot finish on another
	state3, cookie := start(t, app, host, nil)
	if res := authDo(app, authRequest("/authcog?callback=h&state="+url.QueryEscape(state3), "app.lvh.me:3000", []*http.Cookie{cookie})); res.StatusCode != http.StatusBadRequest {
		t.Errorf("changed destination: %d, want 400", res.StatusCode)
	}
}

func TestDevImpersonation(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	me := func(remote, auth string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/me", strings.NewReader("{}"))
		req.RemoteAddr = remote
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", auth)
		return do(app, req)
	}
	for _, tc := range []struct {
		name, remote, auth string
		status             int
		ref                any
	}{
		{"email from loopback", "127.0.0.1:1234", "Bearer ann@example.com", 200, ann.Ref},
		{"ref from ipv6 loopback", "[::1]:1234", "Bearer " + ann.Ref, 200, ann.Ref},
		{"remote is ignored", "10.0.0.1:1234", "Bearer ann@example.com", 200, nil},
		{"unknown user is a plain token", "127.0.0.1:1234", "Bearer nobody@example.com", 200, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := me(tc.remote, tc.auth)
			if status != tc.status {
				t.Fatalf("status = %d, body %s", status, body)
			}
			if status != 200 {
				return
			}
			var ref any
			if data, ok := decode(t, body)["data"].(map[string]any); ok {
				ref = data["ref"]
			}
			if ref != tc.ref {
				t.Errorf("data ref = %v, want %v (%s)", ref, tc.ref, body)
			}
		})
	}

	app.Config.Env = "production"
	if status, body := me("127.0.0.1:1234", "Bearer ann@example.com"); status != 200 || decode(t, body)["data"] != nil {
		t.Errorf("production bearer: %d %s, want guest", status, body)
	}
	app.Config.Env = "test"

	req := httptest.NewRequest(http.MethodGet, "/x?uref=ann@example.com&a=1", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	res := authDo(app, req)
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/x?a=1" || cookieNamed(res, "lux_session") == nil {
		t.Errorf("uref = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
}

// A Bearer request skips the CSRF check, so the session cookie must not log it in; other
// Authorization schemes (Basic, which browsers send on their own) keep the cookie login.
func TestBearerIgnoresSessionCookie(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/who", func(c *Ctx) error { return c.Text(http.StatusOK, "user="+c.UserRef()) })
	})
	ann := createUser(t, app, "ann@example.com", "Ann")
	cookie := loginCookie(t, app, ann.Ref, 0)
	for _, tc := range []struct{ auth, want string }{
		{"", "user=" + ann.Ref},
		{"Basic YW5uOnNlY3JldA==", "user=" + ann.Ref},
		{"Bearer some-api-key", "user="},
	} {
		req := httptest.NewRequest(http.MethodGet, "/who", nil) // not localhost: no impersonation
		req.AddCookie(cookie)
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		if _, body := do(app, req); body != tc.want {
			t.Errorf("Authorization %q: %q, want %q", tc.auth, body, tc.want)
		}
	}
}

// Bearer is the header's trimmed token; Impersonated marks only the dev Bearer user.
func TestBearerAndImpersonated(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/who", func(c *Ctx) error {
			token, ok := c.Bearer()
			return c.Text(http.StatusOK, strings.Join([]string{token, strconv.FormatBool(ok), c.UserRef(), strconv.FormatBool(c.Impersonated())}, "|"))
		})
	})
	ann := createUser(t, app, "ann@example.com", "Ann")
	for _, tc := range []struct{ remote, auth, want string }{
		{"10.0.0.1:1234", "", "|false||false"},
		{"10.0.0.1:1234", "Bearer  some-key ", "some-key|true||false"},
		{"127.0.0.1:1234", "Bearer ann@example.com", "ann@example.com|true|" + ann.Ref + "|true"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/who", nil)
		req.RemoteAddr = tc.remote
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		if _, body := do(app, req); body != tc.want {
			t.Errorf("%s %q: %q, want %q", tc.remote, tc.auth, body, tc.want)
		}
	}
}

func TestSessionUserFromCache(t *testing.T) {
	counter := &userQueryCounter{}
	app := newApp(t, func(pc *pgxpool.Config) { pc.ConnConfig.Tracer = counter }, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	cookie := loginCookie(t, app, ann.Ref, 0)
	me := func() (*http.Response, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/me", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", testCSRF)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		data, _ := decode(t, rec.Body.String())["data"].(map[string]any)
		return rec.Result(), data
	}

	counter.n.Store(0)
	for range 3 {
		if _, data := me(); data["name"] != "Ann" {
			t.Fatalf("me = %v", data)
		}
	}
	if n := counter.n.Load(); n != 1 {
		t.Errorf("user queries for 3 requests = %d, want 1", n)
	}

	ann.Name = "Ann Renamed"
	if err := system(app).Update(ann); err != nil {
		t.Fatal(err)
	}
	if _, data := me(); data["name"] != "Ann Renamed" {
		t.Errorf("me after update = %v", data)
	}

	if err := system(app).Delete(ann); err != nil {
		t.Fatal(err)
	}
	res, data := me()
	if data != nil {
		t.Errorf("me after delete = %v, want guest", data)
	}
	if c := cookieNamed(res, "lux_session"); c == nil || c.MaxAge >= 0 {
		t.Errorf("session cookie not cleared: %+v", c)
	}
}

func TestCachedRowRoundTrip(t *testing.T) {
	app := newApp(t, nil, func(a *App) { Register[itemV2](a, "item") })
	note := "a <note> & more"
	in := &itemV2{Title: "t", Count: 42, Tags: []string{"x", "y"}, Note: &note}
	empty := &itemV2{Title: "empty"}
	for _, obj := range []*itemV2{in, empty} {
		if err := system(app).Create(obj); err != nil {
			t.Fatal(err)
		}
	}
	s := app.byName["item"]
	for _, want := range []*itemV2{in, empty} {
		for range 2 { // first from the database, then from the cache
			got, err := app.cachedRow(context.Background(), s, want.Ref)
			if err != nil {
				t.Fatal(err)
			}
			g := got.(*itemV2)
			if want.Tags == nil {
				want.Tags = []string{}
			}
			g.epoch, want.epoch = 0, 0
			if !reflect.DeepEqual(g, want) {
				t.Errorf("cached row =\n%+v\nwant\n%+v", g, want)
			}
			g.Title = "mutated"
		}
	}
	if got, err := app.cachedRow(context.Background(), s, "missing"); got != nil || err != nil {
		t.Errorf("missing row = %v, %v", got, err)
	}
}

func TestLogoutAll(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	post := func(action string, c *http.Cookie) (*http.Response, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/api/"+action, nil)
		req.Header.Set("X-CSRF-Token", testCSRF)
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		res := decode(t, rec.Body.String())
		data, _ := res["data"].(map[string]any)
		if res["ok"] != true {
			data = res["error"].(map[string]any)
		}
		return rec.Result(), data
	}
	laptop, phone := loginCookie(t, app, ann.Ref, 0), loginCookie(t, app, ann.Ref, 0)
	if _, me := post("auth/me", phone); me["ref"] != ann.Ref {
		t.Fatalf("phone before = %v", me)
	}
	if res, _ := post("auth/logout_all", laptop); res.StatusCode != 200 || cookieNamed(res, "lux_session") == nil {
		t.Fatalf("logout_all = %d", res.StatusCode)
	}
	res, me := post("auth/me", phone)
	if me != nil {
		t.Errorf("phone after logout_all = %v, want guest", me)
	}
	if c := cookieNamed(res, "lux_session"); c == nil || c.MaxAge >= 0 {
		t.Errorf("phone cookie not cleared: %+v", c)
	}
	if _, me := post("auth/me", loginCookie(t, app, ann.Ref, 1)); me["ref"] != ann.Ref {
		t.Errorf("new session after logout_all = %v", me)
	}
	if status, body := call(t, app, "ann@example.com", "user/update", `{"ref":"`+ann.Ref+`","session_version":0}`); status != 400 {
		t.Errorf("user/update session_version = %d %s", status, body)
	}
}

func TestAuthActionOverride(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		API(a, Spec{Name: "auth/logout_all"}, func(c *Ctx, _ struct{}) (any, error) {
			c.Logout()
			return "this browser only", nil
		})
	})
	ann := createUser(t, app, "ann@example.com", "Ann")
	laptop, phone := loginCookie(t, app, ann.Ref, 0), loginCookie(t, app, ann.Ref, 0)
	post := func(action string, c *http.Cookie) map[string]any {
		req := httptest.NewRequest(http.MethodPost, "/api/"+action, nil)
		req.Header.Set("X-CSRF-Token", testCSRF)
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		return decode(t, rec.Body.String())
	}
	if res := post("auth/logout_all", laptop); res["data"] != "this browser only" {
		t.Fatalf("override not used: %v", res)
	}
	if me, _ := post("auth/me", phone)["data"].(map[string]any); me["ref"] != ann.Ref {
		t.Errorf("phone after the app's logout_all = %v, want still signed in", me)
	}
}

func TestSafeRedirect(t *testing.T) {
	for target, want := range map[string]string{
		"/lists/1?a=b":        "/lists/1?a=b",
		"":                    "/",
		"https://evil.com/":   "/",
		"//evil.com":          "/",
		"/\\evil.com":         "/",
		"/\t/evil.com":        "/",
		"/\n/evil.com":        "/",
		"/authcog?callback=x": "/",
		"evil.com":            "/",
	} {
		if got := SafeRedirect(target, "/authcog"); got != want {
			t.Errorf("SafeRedirect(%q) = %q, want %q", target, got, want)
		}
	}
}
