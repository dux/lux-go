package asset

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestServe(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "public")
	at := time.Unix(1700000000, 0)
	write(t, filepath.Join(dir, "assets/app.0123abcd.js"), "bundle", at)
	write(t, filepath.Join(dir, "assets/app.js"), "plain", at)
	write(t, filepath.Join(dir, "img/0123abcd.0123abcd.png"), "img", at)
	write(t, filepath.Join(dir, "font.woff2"), "font", at)
	write(t, filepath.Join(dir, "about"), "page-named file", at)
	write(t, filepath.Join(dir, "data.abcdef"), "long ext", at)
	write(t, filepath.Join(root, "secret.txt"), "secret", at)

	serve := func(method, target string) (bool, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		w.Header().Set("Cache-Control", "no-store") // as an app's Before hook sets for pages
		return Serve(w, httptest.NewRequest(method, target, nil), dir), w
	}
	for _, c := range []struct {
		target, body, cache string
	}{
		{"/assets/app.0123abcd.js", "bundle", "public, max-age=31536000, immutable"},
		{"/assets/app.js", "plain", ""},
		{"/img/0123abcd.0123abcd.png", "img", ""}, // fingerprinted names count under /assets/ only
		{"/font.woff2", "font", ""},
	} {
		ok, w := serve(http.MethodGet, c.target)
		if !ok || w.Body.String() != c.body || w.Header().Get("Cache-Control") != c.cache {
			t.Errorf("%s: served %v, body %q, Cache-Control %q", c.target, ok, w.Body.String(), w.Header().Get("Cache-Control"))
		}
	}
	// what Serve leaves to the routes: the root, a dir, a missing file, a write, a path out of
	// dir, and paths without a 2-5 character extension, even when such a file exists
	for _, c := range [][2]string{
		{http.MethodGet, "/"},
		{http.MethodGet, "/assets"},
		{http.MethodGet, "/nope.js"},
		{http.MethodPost, "/assets/app.js"},
		{http.MethodGet, "/../secret.txt"},
		{http.MethodGet, "/about"},
		{http.MethodGet, "/data.abcdef"},
	} {
		if ok, w := serve(c[0], c[1]); ok || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: served %v, body %q, Cache-Control %q", c[0], c[1], ok, w.Body.String(), w.Header().Get("Cache-Control"))
		}
	}
}
