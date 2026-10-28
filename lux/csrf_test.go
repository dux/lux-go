package lux

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestCSRF(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.CSRFExempt("/saml/acs/")
		a.Post("/form", func(c *Ctx) error { return c.Text(http.StatusOK, c.R.PostFormValue("name")) })
		a.Post("/saml/acs/{id}", func(c *Ctx) error { return c.Text(http.StatusOK, "acs") })
		API(a, Spec{Name: "util/echo", Public: true}, func(c *Ctx, p echoParams) (any, error) { return p.Text, nil })
	})
	createUser(t, app, "ann@example.com", "Ann")
	withToken := sessionCookie(t, app, map[string]any{csrfKey: testCSRF})
	noToken := sessionCookie(t, app, map[string]any{"locale": "hr"})
	jsonPost := func(cookie *http.Cookie, header ...string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/util/echo", strings.NewReader(`{"text":"hi"}`))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		return req
	}
	formPost := func(path string, cookie *http.Cookie, form url.Values) *http.Request {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		return req
	}

	for _, tc := range []struct {
		name   string
		req    *http.Request
		status int
		body   string
	}{
		{"header, JSON body still read", jsonPost(withToken, "X-CSRF-Token", testCSRF), 200, `{"ok":true,"data":"hi"}` + "\n"},
		{"form field", formPost("/form", withToken, url.Values{"_csrf": {testCSRF}, "name": {"ann"}}), 200, "ann"},
		{"missing", jsonPost(withToken), 403, ""},
		{"wrong", jsonPost(withToken, "X-CSRF-Token", "nope"), 403, ""},
		{"wrong form field", formPost("/form", withToken, url.Values{"_csrf": {"nope"}}), 403, ""},
		{"session without a token", jsonPost(noToken, "X-CSRF-Token", ""), 403, ""},
		{"no session cookie", jsonPost(nil), 200, `{"ok":true,"data":"hi"}` + "\n"},
		{"Bearer header", jsonPost(withToken, "Authorization", "Bearer ann@example.com"), 200, `{"ok":true,"data":"hi"}` + "\n"},
		{"Basic header", jsonPost(withToken, "Authorization", "Basic YW5uOnNlY3JldA=="), 403, ""},
		{"exempt prefix", formPost("/saml/acs/1", withToken, nil), 200, "acs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := do(app, tc.req)
			if status != tc.status {
				t.Fatalf("status = %d, want %d (%s)", status, tc.status, body)
			}
			if tc.status == 403 && strings.HasPrefix(tc.req.URL.Path, "/api/") && errorOf(t, body)["code"] != "csrf" {
				t.Errorf("error = %s, want code csrf", body)
			}
			if tc.body != "" && body != tc.body {
				t.Errorf("body = %q, want %q", body, tc.body)
			}
		})
	}

	req := httptest.NewRequest(http.MethodGet, "/api", nil)
	req.AddCookie(withToken)
	if status, _ := do(app, req); status != 200 {
		t.Errorf("GET with the session cookie and no token = %d, want 200", status)
	}
}

// Multipart spill files go away after the request, whether the handler or the CSRF check parsed
// the form, and the check reads at most maxFormBody.
func TestCSRFMultipartTempFiles(t *testing.T) {
	app := newApp(t, nil, func(a *App) {
		a.Post("/upload", func(c *Ctx) error {
			if err := c.R.ParseMultipartForm(1 << 10); err != nil {
				return err
			}
			return c.Text(http.StatusOK, "ok")
		})
	})
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	cookie := sessionCookie(t, app, map[string]any{csrfKey: testCSRF})
	upload := func(size int, token string, header ...string) *http.Request {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		if token != "" {
			_ = mw.WriteField(csrfKey, token)
		}
		fw, err := mw.CreateFormFile("file", "big.bin")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(make([]byte, size))
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/upload", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		req.AddCookie(cookie)
		return req
	}

	for _, tc := range []struct {
		name   string
		req    *http.Request
		status int
	}{
		{"handler parses", upload(1<<20, "", "X-CSRF-Token", testCSRF), 200},
		{"form field", upload(1<<20, testCSRF), 200},
		{"no token past the cap", upload(maxFormBody+1<<20, ""), 403},
		{"form field past the cap", upload(maxFormBody+1<<20, testCSRF), 403},
	} {
		if status, body := do(app, tc.req); status != tc.status {
			t.Errorf("%s: status = %d, want %d (%s)", tc.name, status, tc.status, body)
		}
		if files, _ := os.ReadDir(tmp); len(files) > 0 {
			t.Errorf("%s: %d temp files left", tc.name, len(files))
		}
	}
}
