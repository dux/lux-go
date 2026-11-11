package lux

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// localeFiles holds the parsed <dir>/<namespace>/<lang>.txt files by path: production reads them
// all once (App.loadFiles), development re-reads a file when its mtime changes.
type localeFiles struct {
	boot map[string]map[string]string // production

	mu    sync.Mutex
	files map[string]localeFile // development
}

type localeFile struct {
	mtime time.Time
	keys  map[string]string // nil when the file does not exist
}

// load reads every <dir>/<namespace>/<lang>.txt for production; a missing dir has none.
func (l *localeFiles) load(dir string) error {
	nss, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	l.boot = map[string]map[string]string{}
	for _, ns := range nss {
		if !ns.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, ns.Name()))
		if err != nil {
			return err
		}
		for _, f := range files {
			if f.IsDir() || filepath.Ext(f.Name()) != ".txt" {
				continue
			}
			path := filepath.Join(dir, ns.Name(), f.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			l.boot[path] = parseLocale(string(data))
		}
	}
	return nil
}

// get is the value of key in dir/ns/lang.txt.
func (l *localeFiles) get(dir, ns, lang, key string, dev bool) (string, bool) {
	path := filepath.Join(dir, ns, lang+".txt")
	if !dev {
		v, ok := l.boot[path][key]
		return v, ok
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var mtime time.Time
	if info, err := os.Stat(path); err == nil {
		mtime = info.ModTime()
	}
	f, ok := l.files[path]
	if !ok || !mtime.Equal(f.mtime) {
		f = localeFile{mtime: mtime}
		if data, err := os.ReadFile(path); err == nil {
			f.keys = parseLocale(string(data))
		}
		if l.files == nil {
			l.files = map[string]localeFile{}
		}
		l.files[path] = f
	}
	v, ok := f.keys[key]
	return v, ok
}

// parseLocale reads the lux-fw format: one "key: value" per line, the key trimmed and one space
// after the colon dropped; blank lines and lines without a colon are skipped.
func parseLocale(text string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(line) == "" {
			continue
		}
		out[strings.TrimSpace(key)] = strings.TrimPrefix(value, " ")
	}
	return out
}

// detectLocale picks the request's locale: a leading /<lang> path segment for an available
// locale, stripped from the path before routing and remembered in the session; else the
// session's; else the default.
func (a *App) detectLocale(c *Ctx) {
	available := a.Config.Locale.Available
	if len(available) == 0 {
		return
	}
	u := c.R.URL
	lang, rest, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if slices.Contains(available, lang) {
		u.Path = "/" + rest
		if u.RawPath != "" {
			u.RawPath = "/" + strings.TrimPrefix(strings.TrimPrefix(u.RawPath, "/"+lang), "/")
		}
		c.locale = lang
		if c.Session().GetString("locale") != lang {
			c.Session().Set("locale", lang)
		}
		return
	}
	if lang := c.Session().GetString("locale"); slices.Contains(available, lang) {
		c.locale = lang
	}
}

// Locale is the request's locale code, Config.Locale.Default when none was picked.
func (c *Ctx) Locale() string {
	if c.locale != "" {
		return c.locale
	}
	return c.App.Config.Locale.Default
}

// LocalePath is the current path and query under the /<lang> prefix, for a language switcher:
// the link records the choice in the session, the default locale included.
func (c *Ctx) LocalePath(lang string) string {
	path := "/" + lang
	if c.R == nil {
		return path
	}
	if p := c.R.URL.EscapedPath(); p != "/" {
		path += p
	}
	if c.R.URL.RawQuery != "" {
		path += "?" + c.R.URL.RawQuery
	}
	return path
}

// T translates "<namespace>.<key>" from <locale.dir>/<namespace>/<locale>.txt, then from the
// default locale's file, then the "fallback" arg, else returns "[key]". args are name, value
// pairs: each %{name} is replaced by the value, the fallback included.
//
//	{{.T "auth.continue_to" "name" .Var.realm.Name "fallback" "Continue"}}
func (c *Ctx) T(key string, args ...any) string {
	cfg := c.App.Config
	lang, dev := c.Locale(), cfg.Dev()
	val, found := "", false
	if ns, sub, ok := strings.Cut(key, "."); ok && ns != "" && sub != "" && (dev || c.App.loadFiles() == nil) {
		val, found = c.App.localeFiles.get(cfg.Locale.Dir, ns, lang, sub, dev)
		if !found && lang != cfg.Locale.Default {
			val, found = c.App.localeFiles.get(cfg.Locale.Dir, ns, cfg.Locale.Default, sub, dev)
		}
	}
	for i := 0; !found && i+1 < len(args); i += 2 {
		if args[i] == "fallback" {
			val, found = fmt.Sprint(args[i+1]), true
		}
	}
	if !found {
		return "[" + key + "]"
	}
	for i := 0; i+1 < len(args); i += 2 {
		if name := fmt.Sprint(args[i]); name != "fallback" {
			val = strings.ReplaceAll(val, "%{"+name+"}", fmt.Sprint(args[i+1]))
		}
	}
	return val
}
