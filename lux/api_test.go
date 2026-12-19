package lux

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type echoParams struct {
	Text  string           `json:"text" lux:"required" doc:"what to echo"`
	Times *int             `json:"times"`
	Tags  []string         `json:"tags"`
	Meta  map[string]any   `json:"meta"`
	Rows  []map[string]any `json:"rows"`
}

func apiApp(t *testing.T) (*App, *User, *User) {
	t.Helper()
	app := newApp(t, nil, func(a *App) {
		API(a, Spec{Name: "util/echo", Summary: "Echoes.", Public: true}, func(c *Ctx, p echoParams) (any, error) {
			return p, nil
		})
	})
	return app, createUser(t, app, "ann@example.com", "Ann"), createUser(t, app, "bob@example.com", "Bob")
}

func errorOf(t *testing.T, body string) map[string]any {
	t.Helper()
	res := decode(t, body)
	if res["ok"] != false {
		t.Fatalf("not a failure: %s", body)
	}
	return res["error"].(map[string]any)
}

func TestAPICreateShowUpdateDelete(t *testing.T) {
	app, ann, bob := apiApp(t)

	status, body := call(t, app, "ann@example.com", "project/create", `{"name":"Alpha","owner_ref":"`+bob.Ref+`","description":null}`)
	if status != 200 {
		t.Fatalf("create = %d %s", status, body)
	}
	data := decode(t, body)["data"].(map[string]any)
	ref := data["ref"].(string)
	wantCreator := map[string]any{"ref": ann.Ref, "name": "Ann", "email": "ann@example.com", "avatar": ""}
	if !reflect.DeepEqual(data["creator"], wantCreator) || data["owner"].(map[string]any)["name"] != "Bob" || data["description"] != "-" {
		t.Errorf("create data = %v", data)
	}
	// Defaults run before the params: a sent zero value wins over the default
	status, body = call(t, app, "ann@example.com", "project/create", `{"name":"Beta","owner_ref":"`+bob.Ref+`","description":""}`)
	if status != 200 || decode(t, body)["data"].(map[string]any)["description"] != "" {
		t.Errorf("create with blank description = %d %s", status, body)
	}

	status, body = call(t, app, "bob@example.com", "project/show", `{"ref":"`+ref+`"}`)
	if status != 200 || decode(t, body)["data"].(map[string]any)["name"] != "Alpha" {
		t.Errorf("show = %d %s", status, body)
	}

	createUser(t, app, "carl@example.com", "Carl")
	status, body = call(t, app, "carl@example.com", "project/update", `{"ref":"`+ref+`","name":"Mine"}`)
	if status != 403 || errorOf(t, body)["message"] != "not your project" {
		t.Errorf("update by stranger = %d %s", status, body)
	}

	status, body = call(t, app, "bob@example.com", "project/update", `{"ref":"`+ref+`","description":"<b>&</b>"}`)
	if status != 200 || !strings.Contains(body, `"description":"<b>&</b>"`) || !strings.Contains(body, `"name":"Alpha"`) {
		t.Errorf("update = %d %s", status, body)
	}

	status, body = call(t, app, "bob@example.com", "project/delete", `{"ref":"`+ref+`"}`)
	if status != 200 || body != `{"ok":true,"data":null}` {
		t.Errorf("delete = %d %q", status, body)
	}
	status, body = call(t, app, "bob@example.com", "project/show", `{"ref":"`+ref+`"}`)
	if status != 404 || errorOf(t, body)["code"] != "not_found" {
		t.Errorf("show deleted = %d %s", status, body)
	}
}

func TestAPIRefusals(t *testing.T) {
	app, ann, _ := apiApp(t)
	long := strings.Repeat("x", 101)
	for _, tc := range []struct {
		name, as, action, body string
		status                 int
		code, message          string
		fields                 map[string]any
	}{
		{"guest", "", "project/create", `{}`, 401, "unauthorized", "log in first", nil},
		{"unknown action", "ann@example.com", "project/nope", `{}`, 404, "unknown_action", "no action project/nope; see GET /api", nil},
		{"unknown param", "ann@example.com", "project/create", `{"nam":"x"}`, 400, "invalid_request", `project/create takes no param "nam"; it takes: name, description, owner_ref`, nil},
		{"not an object", "ann@example.com", "project/create", `[1]`, 400, "invalid_request", "the body must be one JSON object", nil},
		{"missing required", "ann@example.com", "project/create", `{"name":"  "}`, 400, "invalid_request", "name is required, owner_ref is required",
			map[string]any{"name": "is required", "owner_ref": "is required"}},
		{"wrong type", "ann@example.com", "project/create", `{"name":5,"owner_ref":"x"}`, 400, "invalid_request", "name must be a string",
			map[string]any{"name": "must be a string"}},
		{"tag validation", "ann@example.com", "project/create", `{"name":"` + long + `","owner_ref":"x"}`, 400, "invalid_request", "name is too long (max 100)",
			map[string]any{"name": "is too long (max 100)"}},
		{"policy error", "ann@example.com", "user/create", `{"email":"new@example.com"}`, 403, "forbidden", "users are created by sign-in", nil},
		{"plain policy error", "ann@example.com", "user/update", `{"ref":"` + mustRef(t, app, "bob@example.com") + `","name":"x"}`, 403, "forbidden", "not you", nil},
		{"email validation", "ann@example.com", "user/update", `{"ref":"` + ann.Ref + `","email":"Ann <ann@example.com>"}`, 400, "invalid_request", "email must be a valid email",
			map[string]any{"email": "must be a valid email"}},
		{"unique", "ann@example.com", "user/update", `{"ref":"` + ann.Ref + `","email":"bob@example.com"}`, 400, "invalid_request", "email is already taken",
			map[string]any{"email": "is already taken"}},
		{"typed params", "", "util/echo", `{"times":1.5,"tags":"a","meta":[],"rows":[1]}`, 400, "invalid_request", "text is required, times must be an integer, tags must be an array of strings, meta must be an object, rows must be an array of objects",
			map[string]any{"text": "is required", "times": "must be an integer", "tags": "must be an array of strings", "meta": "must be an object", "rows": "must be an array of objects"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := call(t, app, tc.as, tc.action, tc.body)
			e := errorOf(t, body)
			if status != tc.status || e["code"] != tc.code || e["message"] != tc.message {
				t.Errorf("got %d %s", status, body)
			}
			if fields, _ := e["fields"].(map[string]any); !reflect.DeepEqual(fields, tc.fields) {
				t.Errorf("fields = %v, want %v", fields, tc.fields)
			}
		})
	}
}

func mustRef(t *testing.T, app *App, email string) string {
	t.Helper()
	u, err := FindBy[User](system(app), "email", email)
	if err != nil {
		t.Fatal(err)
	}
	return u.Ref
}

func TestAPITransport(t *testing.T) {
	app, _, _ := apiApp(t)
	post := func(contentType, origin, body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/api/util/echo", strings.NewReader(body))
		req.Host = "lvh.me:3000"
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		return do(app, req)
	}
	if status, body := post("application/json; charset=utf-8", "http://lvh.me:3000", `{"text":"hi","times":2,"tags":["a"],"meta":{"k":1},"rows":[{"kind":"hero"}]}`); status != 200 ||
		body != `{"ok":true,"data":{"text":"hi","times":2,"tags":["a"],"meta":{"k":1},"rows":[{"kind":"hero"}]}}` {
		t.Errorf("echo = %d %s", status, body)
	}
	if status, body := post("text/plain", "", `{"text":"hi"}`); status != 400 || errorOf(t, body)["message"] != "Content-Type must be application/json" {
		t.Errorf("content type = %d %s", status, body)
	}
	if status, body := post("application/json", "http://evil.test", `{"text":"hi"}`); status != 403 || errorOf(t, body)["message"] != "cross-origin request" {
		t.Errorf("cross origin = %d %s", status, body)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/project/show", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != 405 || rec.Header().Get("Allow") != "POST" || errorOf(t, rec.Body.String())["code"] != "method_not_allowed" {
		t.Errorf("GET action = %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if status, body := do(app, httptest.NewRequest(http.MethodPost, "/api/nope", nil)); status != 404 || errorOf(t, body)["code"] != "unknown_action" {
		t.Errorf("one-segment path = %d %s", status, body)
	}
}

func TestRegisterAfterStartPanics(t *testing.T) {
	app, _, _ := apiApp(t)
	app.Handler()
	defer func() {
		if p := recover(); p != "lux: register before Run" {
			t.Errorf("panic = %v", p)
		}
	}()
	app.Get("/late", func(*Ctx) error { return nil })
}

func TestRoutes(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/p/{slug}", func(c *Ctx) error {
			switch c.Param("slug") {
			case "missing":
				return NotFound("no such page")
			case "boom":
				panic("boom")
			}
			return c.Text(200, "page "+c.Param("slug"))
		})
	})
	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/p/home", 200, "page home"},
		{"/p/missing", 404, "no such page\n"},
		{"/p/boom", 500, "panic: boom (error id "},
	} {
		if status, body := do(app, httptest.NewRequest(http.MethodGet, tc.path, nil)); status != tc.status || !strings.HasPrefix(body, tc.body) {
			t.Errorf("%s = %d %q", tc.path, status, body)
		}
	}
}

// Groups split requests by host: an exact subdomain beats "*", which beats Default, and the root
// host is never an outside host. A group's Before hooks run for its paths (ahead of its 404) but
// never for app routes, and a hook that answers ends routing.
func TestGroups(t *testing.T) {
	var seen []string
	app := newApp(t, nil, func(a *App) {
		a.Before(func(c *Ctx) error { seen = append(seen, "app:"+c.Group()); return nil })
		a.Get("/shared", func(c *Ctx) error { return c.Text(200, "app") })
		hook := func(c *Ctx) error {
			seen = append(seen, "hook:"+c.Group())
			if c.R.URL.Path == "/moved" {
				return c.Redirect("/")
			}
			return nil
		}
		named := func(c *Ctx) error { return c.Text(200, c.Group()+" "+c.Param("ref")) }
		promo := a.Group("promo").Subdomain("", "www").Before(hook)
		promo.Get("/{$}", named)
		promo.Get("/shared", named)
		promo.Match("GET POST", "/form", named)
		a.Group("dash").Subdomain("app").Before(hook).Get("/p/{ref}", named)
		a.Group("tenant").Subdomain("*").Default().Before(hook).Handle("/", named)
	})
	for _, tc := range []struct {
		method, url string
		status      int
		body        string
		seen        []string
	}{
		{"GET", "http://lvh.me:3000/", 200, "promo ", []string{"app:promo", "hook:promo"}},
		{"GET", "http://www.lvh.me:3000/", 200, "promo ", []string{"app:promo", "hook:promo"}},
		{"GET", "http://app.lvh.me:3000/p/7", 200, "dash 7", []string{"app:dash", "hook:dash"}},
		{"GET", "http://app.lvh.me:3000/", 404, "no page at /", []string{"app:dash", "hook:dash"}},
		{"POST", "http://app.lvh.me:3000/p/7", 405, "POST is not allowed on /p/7; use GET, HEAD", []string{"app:dash", "hook:dash"}},
		{"GET", "http://acme.lvh.me:3000/x", 200, "tenant ", []string{"app:tenant", "hook:tenant"}},
		{"GET", "http://a.b.lvh.me:3000/x", 200, "tenant ", []string{"app:tenant", "hook:tenant"}},
		{"GET", "http://login.acme.example/x", 200, "tenant ", []string{"app:tenant", "hook:tenant"}},
		{"GET", "http://lvh.me:3000/shared", 200, "app", []string{"app:promo"}},
		{"GET", "http://lvh.me:3000/moved", http.StatusFound, "", []string{"app:promo", "hook:promo"}},
		{"POST", "http://lvh.me:3000/form", 200, "promo ", []string{"app:promo", "hook:promo"}},
		{"PUT", "http://lvh.me:3000/form", 405, "PUT is not allowed on /form; use GET, HEAD, POST", []string{"app:promo", "hook:promo"}},
	} {
		seen = nil
		status, body := do(app, httptest.NewRequest(tc.method, tc.url, nil))
		if status != tc.status || !strings.HasPrefix(body, tc.body) || !reflect.DeepEqual(seen, tc.seen) {
			t.Errorf("%s %s = %d %q, hooks %v", tc.method, tc.url, status, body, seen)
		}
	}
}

// An Isolated group's hosts never reach the app routes: lux's /api, auth and /healthcheck and the
// app's own routes answer there as the group's paths, while other hosts keep them.
func TestIsolatedGroup(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/shared", func(c *Ctx) error { return c.Text(200, "app") })
		a.Group("promo").Subdomain("")
		site := a.Group("site").Subdomain("*").Default().Isolated()
		site.Get("/shared", func(c *Ctx) error { return c.Text(200, "site shared") })
		site.Get("/api/{rest...}", func(c *Ctx) error { return c.Text(200, "site api") })
	})
	for _, tc := range []struct {
		method, url string
		status      int
		body        string
	}{
		{"GET", "http://lvh.me:3000/shared", 200, "app"},
		{"GET", "http://lvh.me:3000/healthcheck", 200, "ok"},
		{"GET", "http://lvh.me:3000/api/openapi.json", 200, "{"},
		{"GET", "http://acme.lvh.me:3000/shared", 200, "site shared"},
		{"GET", "http://acme.lvh.me:3000/api/openapi.json", 200, "site api"},
		{"POST", "http://acme.example/api/util/echo", 405, "POST is not allowed on /api/util/echo"},
		{"GET", "http://acme.example/healthcheck", 404, "no page at /healthcheck"},
		{"GET", "http://acme.example/authcog", 404, "no page at /authcog"},
	} {
		status, body := do(app, httptest.NewRequest(tc.method, tc.url, nil))
		if status != tc.status || !strings.HasPrefix(body, tc.body) {
			t.Errorf("%s %s = %d %q", tc.method, tc.url, status, body)
		}
	}
}

// A host no group claims reaches only the app routes, and two groups claiming one host panic.
func TestGroupsUnclaimedHost(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/shared", func(c *Ctx) error { return c.Text(200, "app "+c.Group()) })
		a.Group("dash").Subdomain("app").Get("/p", func(c *Ctx) error { return c.Text(200, "dash") })
		for _, claim := range []func(){
			func() { a.Group("other").Subdomain("APP") },
			func() { a.Group("one").Subdomain("*"); a.Group("two").Subdomain("*") },
		} {
			func() {
				defer func() {
					if p := recover(); p == nil {
						t.Error("a second claim did not panic")
					}
				}()
				claim()
			}()
		}
	})
	for url, want := range map[string]int{"http://lvh.me:3000/p": 404, "http://acme.example/p": 404, "http://app.lvh.me:3000/p": 200} {
		if status, _ := do(app, httptest.NewRequest("GET", url, nil)); status != want {
			t.Errorf("%s = %d, want %d", url, status, want)
		}
	}
	if status, body := do(app, httptest.NewRequest("GET", "http://lvh.me:3000/shared", nil)); status != 200 || body != "app " {
		t.Errorf("unclaimed host app route = %d %q", status, body)
	}
}

// APIBefore sees every action, generated ones too, after the param checks, and its error refuses
// the call before the action runs.
func TestAPIBefore(t *testing.T) {
	var seen []string
	ran := false
	app := newApp(t, nil, func(a *App) {
		API(a, Spec{Name: "util/echo", Summary: "Echoes.", Public: true}, func(c *Ctx, p echoParams) (any, error) {
			ran = true
			return p, nil
		})
		a.APIBefore(func(c *Ctx, name string, p APIParams) error {
			seen = append(seen, name+":"+p.String("text"))
			if p.String("text") == "secret" {
				return Forbidden("not that one")
			}
			return nil
		})
	})
	createUser(t, app, "ann@example.com", "Ann")

	if status, body := call(t, app, "", "util/echo", `{"text":"secret"}`); status != 403 || errorOf(t, body)["message"] != "not that one" || ran {
		t.Errorf("refused echo = %d %s, ran %v", status, body, ran)
	}
	if status, body := call(t, app, "", "util/echo", `{"text":"hi","times":2}`); status != 200 || !ran {
		t.Errorf("echo = %d %s", status, body)
	}
	if status, _ := call(t, app, "", "util/echo", `{}`); status != 400 {
		t.Errorf("echo without text = %d", status)
	}
	if status, _ := call(t, app, "ann@example.com", "project/show", `{"ref":"missing"}`); status != 404 {
		t.Errorf("project/show = %d", status)
	}
	want := []string{"util/echo:secret", "util/echo:hi", "project/show:"}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("hook saw %v, want %v", seen, want)
	}
}

// The api template func runs an action like POST /api does, with the same refusals, and runs a
// repeated call once per request.
func TestAPITemplateFunc(t *testing.T) {
	runs := 0
	views := writeViews(t, map[string]string{
		"main/echo.html":    `{{with api $ "util/echo" "text" "hi" "tags" .Var.tags}}{{.Text}} {{len .Tags}}{{end}}|{{(api $ "util/echo" "tags" .Var.tags "text" "hi").Text}}`,
		"main/unknown.html": `{{api $ "util/echo" "text" "a" "nope" 1}}`,
		"main/hooked.html":  `{{api $ "util/echo" "text" "secret"}}`,
		"main/odd.html":     `{{api $ "util/echo" "text"}}`,
		"main/show.html":    `{{api $ "project/show" "ref" "missing"}}`,
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		API(a, Spec{Name: "util/echo", Summary: "Echoes.", Public: true}, func(c *Ctx, p echoParams) (any, error) {
			runs++
			return p, nil
		})
		a.APIBefore(func(c *Ctx, name string, p APIParams) error {
			if p.String("text") == "secret" {
				return Forbidden("not that one")
			}
			return nil
		})
		a.Before(func(c *Ctx) error {
			c.Var["tags"] = []string{"a", "b"}
			return nil
		})
		a.Get("/v/{name...}", func(c *Ctx) error { return c.RenderIn("", c.Param("name")) })
	})
	createUser(t, app, "ann@example.com", "Ann")

	if rec := get(app, "/v/main/echo", ""); rec.Code != 200 || rec.Body.String() != "hi 2|hi" || runs != 1 {
		t.Errorf("echo = %d %q, ran %d times", rec.Code, rec.Body, runs)
	}
	for _, tc := range []struct {
		path, as string
		status   int
	}{
		{"/v/main/unknown", "", 400},
		{"/v/main/hooked", "", 403},
		{"/v/main/odd", "", 500},
		{"/v/main/show", "", 401},
		{"/v/main/show", "ann@example.com", 404},
	} {
		if rec := get(app, tc.path, tc.as); rec.Code != tc.status {
			t.Errorf("%s as %q = %d %q, want %d", tc.path, tc.as, rec.Code, rec.Body, tc.status)
		}
	}
}

func TestOnlyLimitsGeneratedActions(t *testing.T) {
	app := newApp(t, nil, func(a *App) { Register[itemV1](a, "item", Only("show")) })
	createUser(t, app, "ann@example.com", "Ann")
	if status, body := call(t, app, "ann@example.com", "item/create", `{"title":"x"}`); status != 404 || errorOf(t, body)["code"] != "unknown_action" {
		t.Errorf("item/create = %d %s", status, body)
	}
	if status, body := call(t, app, "ann@example.com", "item/show", `{"ref":"missing"}`); status != 404 || errorOf(t, body)["code"] != "not_found" {
		t.Errorf("item/show = %d %s", status, body)
	}

	fresh := openApp(t, app.Config, app.pool.Config())
	defer func() {
		if p := recover(); p != "lux: item2/list needs a Scope method on itemV2" {
			t.Errorf("panic = %v", p)
		}
	}()
	Register[itemV2](fresh, "item2", Only("list"))
}

// In update, null clears a pointer field; on any other field it still means "leave it as is".
func TestUpdateNullClearsNullableFields(t *testing.T) {
	app := newApp(t, nil, func(a *App) { Register[itemV2](a, "item") })
	createUser(t, app, "ann@example.com", "Ann")
	note := "keep me?"
	item := &itemV2{Title: "a", Count: 3, Note: &note}
	if err := system(app).Create(item); err != nil {
		t.Fatal(err)
	}
	if status, body := call(t, app, "ann@example.com", "item/update", `{"ref":"`+item.Ref+`","note":null,"title":null,"count":null}`); status != 200 {
		t.Fatalf("update = %d %s", status, body)
	}
	got, err := Find[itemV2](system(app), item.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Note != nil || got.Title != "a" || got.Count != 3 {
		t.Errorf("after update: note %v, title %q, count %d", got.Note, got.Title, got.Count)
	}
	if status, body := call(t, app, "ann@example.com", "item/create", `{"title":"b","note":null}`); status != 200 {
		t.Errorf("create with null note = %d %s", status, body)
	}
}

func TestUpdateConflicts(t *testing.T) {
	app, ann, _ := apiApp(t)
	p := createProject(t, app, ann, "Alpha", ann)
	first, _ := Find[Project](as(app, ann), p.Ref)
	second, _ := Find[Project](as(app, ann), p.Ref)
	first.Name = "First"
	if err := as(app, ann).Update(first); err != nil {
		t.Fatal(err)
	}
	second.Name = "Second"
	var e *Error
	if err := as(app, ann).Update(second); !errors.As(err, &e) || e.Status != 409 || e.Code != "conflict" {
		t.Fatalf("stale update err = %v", err)
	}
	if second.UpdatedAt != p.UpdatedAt {
		t.Error("failed update changed the object's updated_at")
	}

	// clients send what they last read, often only to the second
	stale := first.UpdatedAt.Add(-time.Second).Format(time.RFC3339)
	current := first.UpdatedAt.Truncate(time.Second).Format(time.RFC3339)
	status, body := call(t, app, "ann@example.com", "project/update", `{"ref":"`+p.Ref+`","updated_at":"`+stale+`","name":"Third"}`)
	if status != 409 || errorOf(t, body)["code"] != "conflict" {
		t.Errorf("update with stale updated_at = %d %s", status, body)
	}
	status, body = call(t, app, "ann@example.com", "project/update", `{"ref":"`+p.Ref+`","updated_at":"`+current+`","name":"Third"}`)
	if status != 200 || decode(t, body)["data"].(map[string]any)["name"] != "Third" {
		t.Errorf("update with current updated_at = %d %s", status, body)
	}
	if err := system(app).Delete(first); err != nil {
		t.Fatal(err)
	}
	if err := as(app, ann).Update(first); !errors.As(err, &e) || e.Status != 404 {
		t.Errorf("update of deleted row err = %v", err)
	}
}

func TestEmptyBodyNeedsNoContentType(t *testing.T) {
	app, _, _ := apiApp(t)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/me", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer ann@example.com")
	if status, body := do(app, req); status != 200 || decode(t, body)["data"].(map[string]any)["email"] != "ann@example.com" {
		t.Errorf("empty body without Content-Type = %d %s", status, body)
	}
}

func TestStaticFiles(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/hello", func(c *Ctx) error { return c.Text(200, "route") })
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>home</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	app.Config.Static = dir
	for _, tc := range []struct {
		method, path string
		status       int
		body         string
	}{
		{"GET", "/", 200, "<h1>home</h1>"},
		{"GET", "/hello", 200, "route"},
		{"POST", "/", 405, "POST is not allowed on /; use GET, HEAD\n"},
		{"GET", "/nope.txt", 404, "no page at /nope.txt\n"},
	} {
		if status, body := do(app, httptest.NewRequest(tc.method, tc.path, nil)); status != tc.status || body != tc.body {
			t.Errorf("%s %s = %d %q", tc.method, tc.path, status, body)
		}
	}
	if status, body := call(t, app, "", "auth/me", ""); status != 200 || body != `{"ok":true,"data":null}` {
		t.Errorf("api with static on = %d %s", status, body)
	}
}
