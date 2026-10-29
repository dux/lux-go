package lux

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func failApp(t *testing.T) (*App, string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "log", "app.exceptions.log")
	app := newApp(t, nil, func(a *App) {
		a.Config.ExceptionsLog = logPath
		a.Before(func(c *Ctx) error {
			c.Var["org"] = "acme"
			return nil
		})
		a.Get("/err/{n}", func(c *Ctx) error { return fmt.Errorf("row %s failed", c.Param("n")) })
		a.Get("/boom", func(c *Ctx) error { panic("boom") })
		a.Get("/missing", func(c *Ctx) error { return NotFound("no such list") })
		a.Get("/partial", func(c *Ctx) error {
			_, _ = c.W.Write([]byte("partial"))
			panic("late")
		})
		API(a, Spec{Name: "t/err", Public: true}, func(c *Ctx, _ struct{}) (any, error) { return nil, errors.New("disk on fire") })
		API(a, Spec{Name: "t/boom", Public: true}, func(c *Ctx, _ struct{}) (any, error) { panic("api boom") })
	})
	createUser(t, app, "ann@example.com", "Ann")
	return app, logPath
}

func TestFailDevelopment(t *testing.T) {
	app, _ := failApp(t)

	rec := get(app, "/err/7", "")
	if body := rec.Body.String(); rec.Code != 500 || !strings.HasPrefix(body, "row 7 failed (error id ") || !strings.HasSuffix(body, ")\n") {
		t.Errorf("text 500 = %d %q", rec.Code, body)
	}

	rec = get(app, "/boom", "ann@example.com", "Accept", "text/html")
	body := rec.Body.String()
	if rec.Code != 500 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("html 500 = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, want := range []string{"<h1>panic: boom</h1>", `<p class="where"><code>fail_test.go:`, `class="hit"`, "<h2>Stack</h2>", "ann@example.com", "<dt>org</dt><dd>acme</dd>", "<dt>Authorization</dt><dd>[filtered]</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("dev page has no %q", want)
		}
	}
	if strings.Contains(body, "Bearer ann@example.com") {
		t.Error("dev page shows the Authorization header")
	}

	rec = get(app, "/missing", "", "Accept", "text/html")
	if body := rec.Body.String(); rec.Code != 404 || !strings.Contains(body, "<h1>no such list</h1>") || strings.Contains(body, "Stack") {
		t.Errorf("html 404 = %d %q", rec.Code, body)
	}
	rec = get(app, "/nope", "", "Accept", "text/html")
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "<h1>no page at /nope</h1>") {
		t.Errorf("unknown route = %d %q", rec.Code, rec.Body)
	}
	if status, body := do(app, httptest.NewRequest(http.MethodPost, "/err/1", nil)); status != 405 || body != "POST is not allowed on /err/1; use GET, HEAD\n" {
		t.Errorf("wrong method = %d %q", status, body)
	}

	status, body := call(t, app, "", "t/err", "")
	if e := errorOf(t, body); status != 500 || e["code"] != "internal" || e["message"] != "disk on fire" || len(e["id"].(string)) != 8 {
		t.Errorf("api error = %d %s", status, body)
	}
	status, body = call(t, app, "", "t/boom", "")
	if e := errorOf(t, body); status != 500 || e["message"] != "panic: api boom" {
		t.Errorf("api panic = %d %s", status, body)
	}

	rec = get(app, "/partial", "", "Accept", "text/html")
	if rec.Code != 200 || rec.Body.String() != "partial" {
		t.Errorf("panic after writing = %d %q, want the partial answer untouched", rec.Code, rec.Body)
	}
}

func TestFailProduction(t *testing.T) {
	app, _ := failApp(t)
	app.Config.Env = "production"

	rec := get(app, "/err/7", "")
	if body := rec.Body.String(); rec.Code != 500 || !strings.HasPrefix(body, "internal error (error id ") {
		t.Errorf("text 500 = %d %q", rec.Code, body)
	}
	rec = get(app, "/boom", "", "Accept", "text/html")
	body := rec.Body.String()
	if rec.Code != 500 || !strings.Contains(body, "<h1>internal error</h1>") || !strings.Contains(body, "error id <code>") {
		t.Errorf("html 500 = %d %q", rec.Code, body)
	}
	for _, leak := range []string{"boom", "Stack", "fail_test.go", "acme"} {
		if strings.Contains(body, leak) {
			t.Errorf("production page shows %q", leak)
		}
	}
	status, body := call(t, app, "", "t/err", "")
	if e := errorOf(t, body); status != 500 || e["message"] != "internal error" || len(e["id"].(string)) != 8 {
		t.Errorf("api error = %d %s", status, body)
	}
	rec = get(app, "/missing", "", "Accept", "text/html")
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "<h1>no such list</h1>") {
		t.Errorf("html 404 = %d %q", rec.Code, rec.Body)
	}
}

func TestExceptionsLog(t *testing.T) {
	app, logPath := failApp(t)
	get(app, "/err/7?token=abc&q=x", "ann@example.com", "User-Agent", "test-agent", "Cookie", "lux_session=secret")
	get(app, "/err/8", "")
	get(app, "/boom", "")
	get(app, "/missing", "") // a 4xx is not an exception
	get(app, "/partial", "")

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("%d lines, want 4:\n%s", len(lines), data)
	}
	recs := make([]exceptionRecord, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &recs[i]); err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
	}

	first := recs[0]
	if len(first.UID) != 64 || first.Message != "row 7 failed" || first.User != "ann@example.com" || first.IP != "127.0.0.1" ||
		first.Method != "GET" || first.Description != "GET /err/{n}" || first.URL != "http://example.com/err/7?token=[FILTERED]&q=x" {
		t.Errorf("first record = %+v", first)
	}
	if first.Headers["User-Agent"] != "test-agent" || first.Headers["Cookie"] != "" || first.Headers["Authorization"] != "" {
		t.Errorf("headers = %v", first.Headers)
	}
	if _, err := time.Parse(time.RFC3339, first.TS); err != nil || !strings.HasSuffix(first.TS, "Z") {
		t.Errorf("ts = %q", first.TS)
	}
	if recs[1].UID != first.UID || recs[1].Message != "row 8 failed" {
		t.Errorf("same failure on another row: uid %s vs %s", recs[1].UID, first.UID)
	}
	boom := recs[2]
	if boom.UID == first.UID || len(boom.Tags) != 1 || boom.Tags[0] != "panic" || !strings.Contains(boom.Dump, "fail_test.go:") {
		t.Errorf("panic record = %+v", boom)
	}
	if recs[3].Message != "panic: late" || recs[3].UID == boom.UID {
		t.Errorf("partial record = %+v", recs[3])
	}
}

func TestScrubURL(t *testing.T) {
	a := &App{}
	a.SecretParams("User", "user_hash")
	got := a.scrubURL("https://x.test/cb?code=c1&state=s1&callback=k1&user=u1&USER_HASH=h1&username=n&q=x")
	want := "https://x.test/cb?code=[FILTERED]&state=[FILTERED]&callback=[FILTERED]&user=[FILTERED]&USER_HASH=[FILTERED]&username=n&q=x"
	if got != want {
		t.Errorf("scrubURL =\n%s\nwant\n%s", got, want)
	}
}
