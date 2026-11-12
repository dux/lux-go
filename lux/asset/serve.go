package asset

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// fingerprinted is a bundle file named by its content (app.1a2b3c4d.js), as the front-end build
// writes it next to manifest.json.
var fingerprinted = regexp.MustCompile(`\.[0-9a-f]{8}\.[a-z0-9]+$`)

// Serve answers a GET or HEAD for a regular file under dir and reports whether it did, for an
// app that serves its public dir ahead of its routes (from app.Before). A fingerprinted file
// under /assets/ is cached for good; any other file drops the Cache-Control set before the call,
// so the browser revalidates it.
func Serve(w http.ResponseWriter, r *http.Request, dir string) bool {
	if dir == "" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	p := path.Clean("/" + r.URL.Path)
	if p == "/" {
		return false
	}
	file := filepath.Join(dir, filepath.FromSlash(p))
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if strings.HasPrefix(p, "/assets/") && fingerprinted.MatchString(p) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Del("Cache-Control")
	}
	http.ServeFile(w, r, file)
	return true
}
