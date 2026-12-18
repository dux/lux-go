package lux

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// luxRun parses raw for the lux tool cmd and runs run with it.
func luxRun(t *testing.T, cmd Command, run func(Args, *bytes.Buffer) error, raw ...string) (string, error) {
	t.Helper()
	a, _, err := parseArgs(cmd, "lux "+cmd.Name, raw)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = run(a, &out)
	return out.String(), err
}

// render runs a request as the --as user or a guest, indents JSON, fails on an error status and
// refuses a write in production without --write.
func TestLuxRender(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/me", func(c *Ctx) error {
			return c.Text(200, "me="+c.UserRef()+" impersonated="+strconv.FormatBool(c.Impersonated()))
		})
		a.Get("/data", func(c *Ctx) error { return c.JSON(200, map[string]any{"a": 1}) })
		a.Post("/w", func(c *Ctx) error { return c.Text(200, "wrote") })
	})
	ann := createUser(t, app, "ann@example.com", "Ann")
	render := func(raw ...string) (string, error) {
		return luxRun(t, luxRenderCommand(), func(a Args, out *bytes.Buffer) error {
			return runRender(context.Background(), app, a, out)
		}, raw...)
	}
	if out, err := render("/me", "--as", "ann@example.com"); err != nil || out != "me="+ann.Ref+" impersonated=true\n" {
		t.Errorf("as ann: %q %v", out, err)
	}
	if out, err := render("/me"); err != nil || out != "me= impersonated=false\n" {
		t.Errorf("guest: %q %v", out, err)
	}
	if out, err := render("/data"); err != nil || !strings.Contains(out, "{\n  \"a\": 1\n}") {
		t.Errorf("json: %q %v", out, err)
	}
	if out, err := render("/data", "--info"); err != nil || !strings.Contains(out, `"status": 200`) {
		t.Errorf("info: %q %v", out, err)
	}
	if _, err := render("/nope"); err == nil || !strings.Contains(err.Error(), "answered 404") {
		t.Errorf("missing page: %v", err)
	}
	if _, err := render("/me", "--as", "nobody@example.com"); err == nil || !strings.Contains(err.Error(), "no user") {
		t.Errorf("unknown --as: %v", err)
	}
	app.Config.Env = "production"
	defer func() { app.Config.Env = "test" }()
	if _, err := render("POST", "/w"); err == nil || !strings.Contains(err.Error(), "--write") {
		t.Errorf("write in production: %v", err)
	}
	if out, err := render("POST", "/w", "--write"); err != nil || out != "wrote\n" {
		t.Errorf("write in production with --write: %q %v", out, err)
	}
	if out, err := render("/me", "--as", ann.Ref); err != nil || !strings.Contains(out, "me="+ann.Ref) {
		t.Errorf("as by ref in production: %q %v", out, err)
	}
}

// routes lists app and group routes, lux's own, and the actions, filtered on request.
func TestLuxRoutes(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Get("/report", func(c *Ctx) error { return nil })
		a.Group("admin").Subdomain("admin").Get("/panel", func(c *Ctx) error { return nil })
		API(a, Spec{Name: "project/mine", Summary: "My projects."}, func(c *Ctx, p struct{}) (any, error) { return nil, nil })
	})
	var out strings.Builder
	if err := app.printRoutes(&out, ""); err != nil {
		t.Fatal(err)
	}
	fields := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		f := strings.Fields(line)
		fields[f[0]+" "+f[1]] = f[2:]
	}
	for route, want := range map[string]string{
		"GET /report": "", "GET /panel": "group admin", "GET /api": "lux", "POST /api/{model}/{action}": "lux",
		"POST /api/project/mine": "action My projects.", "POST /api/project/show": "action",
	} {
		got, ok := fields[route]
		if !ok || !strings.HasPrefix(strings.Join(got, " "), want) {
			t.Errorf("%s = %v, %v\n%s", route, got, ok, out.String())
		}
	}
	out.Reset()
	if err := app.printRoutes(&out, "MINE"); err != nil || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("filter: %v\n%s", err, out.String())
	}
}

// api lists the actions, calls one as the --as user with its checks, and refuses in production
// without --write.
func TestLuxAPI(t *testing.T) {
	type params struct {
		N int `json:"n" lux:"required"`
	}
	app := newApp(t, nil, func(a *App) {
		API(a, Spec{Name: "project/whoami", Summary: "Who calls."}, func(c *Ctx, p params) (any, error) {
			return map[string]any{"user": c.UserRef(), "n": p.N}, nil
		})
	})
	ann := createUser(t, app, "ann@example.com", "Ann")
	api := func(raw ...string) (string, error) {
		return luxRun(t, luxAPICommand(), func(a Args, out *bytes.Buffer) error {
			return runAPI(context.Background(), app, a, out)
		}, raw...)
	}
	if out, err := api(); err != nil || !strings.Contains(out, "project/whoami") || !strings.Contains(out, "n*") || !strings.Contains(out, "Who calls.") {
		t.Errorf("list: %v\n%s", err, out)
	}
	out, err := api("project/whoami", `{"n":2}`, "--as", "ann@example.com")
	var got map[string]any
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got["user"] != ann.Ref || got["n"] != 2.0 {
		t.Errorf("call: %q %v", out, err)
	}
	for _, c := range [][]string{{"project/whoami", "{}", "--as", "ann@example.com"}, {"project/nope"}, {"project/whoami", "{bad"}} {
		if _, err := api(c...); err == nil {
			t.Errorf("%v: accepted", c)
		}
	}
	app.Config.Env = "production"
	defer func() { app.Config.Env = "test" }()
	if _, err := api("project/whoami", `{"n":1}`, "--as", ann.Ref); err == nil || !strings.Contains(err.Error(), "--write") {
		t.Errorf("production without --write: %v", err)
	}
	if _, err := api("project/whoami", `{"n":1}`, "--as", ann.Ref, "--write"); err != nil {
		t.Errorf("production with --write: %v", err)
	}
}

// config prints the loaded config with secrets and URL passwords masked, whole or one key.
func TestLuxConfig(t *testing.T) {
	app := newApp(t, nil, nil)
	app.Config.DB.URL = "postgres://u:pw@localhost/x"
	config := func(raw ...string) (string, error) {
		return luxRun(t, luxConfigCommand(), func(a Args, out *bytes.Buffer) error { return app.printConfig(out, a) }, raw...)
	}
	out, err := config()
	if err != nil || !strings.Contains(out, "# LUX_ENV=test") || !strings.Contains(out, "host: http://lvh.me:3000") ||
		strings.Contains(out, "0123456789abcdef") || strings.Contains(out, ":pw@") {
		t.Errorf("whole config: %v\n%s", err, out)
	}
	if out, err := config("db.url"); err != nil || !strings.Contains(out, "postgres://u:xxxxx@localhost/x") {
		t.Errorf("db.url: %q %v", out, err)
	}
	if _, err := config("db.nope"); err == nil {
		t.Error("an unknown key is accepted")
	}
}

func TestPsqlURL(t *testing.T) {
	got, err := psqlURL("postgres:///app?host=/tmp&pool_max_conns=4&sslmode=disable")
	if err != nil || strings.Contains(got, "pool_") || !strings.Contains(got, "host=%2Ftmp") || !strings.Contains(got, "sslmode=disable") {
		t.Errorf("psqlURL = %q %v", got, err)
	}
}
