// Package asset links and serves the files of a front-end build in a public dir: bundle files
// under /assets/ by the hashed names of <dir>/manifest.json, and favicons versioned by content.
package asset

import (
	"encoding/json"
	"html/template"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dux/lux-go/lux/crypt"
)

var (
	mu        sync.Mutex
	manifests = map[string]manifest{} // by manifest.json path
	favicons  = map[string]favicon{}  // by favicon.svg path
)

type manifest struct {
	mtime time.Time
	files map[string]string // name -> hashed name
}

type favicon struct {
	mtime time.Time
	v     string
}

// URL is the path of a bundle file: /assets/<hashed name> from <dir>/manifest.json, else
// /assets/<name>?v=<mtime> (development without a build), else /assets/<name>.
func URL(dir, name string, dev bool) string {
	if hashed, ok := Hashed(dir, name, dev); ok {
		return "/assets/" + hashed
	}
	if info, err := os.Stat(filepath.Join(dir, "assets", name)); err == nil {
		return "/assets/" + name + "?v=" + strconv.FormatInt(info.ModTime().Unix(), 10)
	}
	return "/assets/" + name
}

// Hashed is name's entry in <dir>/manifest.json. Production reads the manifest once,
// development again whenever it changes.
func Hashed(dir, name string, dev bool) (string, bool) {
	path := filepath.Join(dir, "manifest.json")
	mu.Lock()
	defer mu.Unlock()
	m, read := manifests[path]
	if !read || dev {
		info, err := os.Stat(path)
		switch {
		case err != nil:
			m = manifest{}
		case !read || !info.ModTime().Equal(m.mtime):
			files := map[string]string{}
			if raw, err := os.ReadFile(path); err == nil {
				if err := json.Unmarshal(raw, &files); err != nil {
					slog.Error("asset: "+path, "err", err)
				}
			}
			m = manifest{mtime: info.ModTime(), files: files}
		}
		manifests[path] = m
	}
	hashed, ok := m.files[name]
	return hashed, ok
}

// Tag is the <link rel="stylesheet"> of a .css name, else the <script>, at URL.
func Tag(dir, name string, dev bool) string {
	url := template.HTMLEscapeString(URL(dir, name, dev))
	if strings.HasSuffix(name, ".css") {
		return `<link rel="stylesheet" href="` + url + `" />`
	}
	return `<script src="` + url + `"></script>`
}

// FaviconTags are the links to /favicon.ico and /favicon.svg with ?v= the first 8 hex of the
// svg's SHA1 (re-hashed when it changes), plus the manifest's apple-touch-icon.png; "" without
// <dir>/favicon.svg.
func FaviconTags(dir string, dev bool) string {
	svg := filepath.Join(dir, "favicon.svg")
	info, err := os.Stat(svg)
	if err != nil {
		return ""
	}
	mu.Lock()
	f := favicons[svg]
	if !info.ModTime().Equal(f.mtime) {
		raw, _ := os.ReadFile(svg)
		f = favicon{mtime: info.ModTime(), v: crypt.SHA1Hex(string(raw))[:8]}
		favicons[svg] = f
	}
	mu.Unlock()
	tags := []string{
		`<link rel="icon" href="/favicon.ico?v=` + f.v + `" sizes="32x32" />`,
		`<link rel="icon" href="/favicon.svg?v=` + f.v + `" type="image/svg+xml" />`,
	}
	if hashed, ok := Hashed(dir, "apple-touch-icon.png", dev); ok {
		tags = append(tags, `<link rel="apple-touch-icon" href="/assets/`+hashed+`" />`)
	}
	return strings.Join(tags, "\n")
}
