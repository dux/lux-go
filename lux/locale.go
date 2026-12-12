package lux

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dux/lux-go/lux/locale"
)

// localePath serves a topic's translations to clients: GET /_lux_/locale/<topic>/<lang>.json.
const localePath = "/_lux_/locale/"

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

// T translates "<topic>.<key>" in the request's locale from <locale.dir>/<topic>/<locale>.txt or
// .yaml (see locale.Catalog.T), falling back to the default locale's file.
//
//	{{.T "auth.continue_to" "name" .Var.realm.Name "fallback" "Continue"}}
func (c *Ctx) T(key string, args ...any) string {
	return c.App.locales().T(c.Locale(), key, args...)
}

// TRaw is T as HTML, for the rare translation that carries markup: the translation (and the
// fallback) is trusted as written, the other args are escaped.
//
//	{{.TRaw "about.view" "view" .Var.path}}
func (c *Ctx) TRaw(key string, args ...any) template.HTML {
	escaped := make([]any, len(args))
	copy(escaped, args)
	for i := 1; i < len(escaped); i += 2 {
		if escaped[i-1] != "fallback" {
			escaped[i] = template.HTMLEscapeString(fmt.Sprint(escaped[i]))
		}
	}
	return template.HTML(c.T(key, escaped...))
}

// serveLocale answers GET /_lux_/locale/<topic>/<lang>.json with the keys of the topic in lang,
// the default language's filled in (locale.Catalog.Topic), for a client's own t(). The topic is
// one of locale.client, lang the default or an available locale. The answer carries an ETag of
// its body and Cache-Control: no-cache, so a browser keeps it and gets a 304 until the
// translations change.
func (a *App) serveLocale(c *Ctx) error {
	topic := c.R.PathValue("topic")
	lang, ok := strings.CutSuffix(c.R.PathValue("file"), ".json")
	if !ok || !slices.Contains(a.Config.Locale.Client, topic) || lang != a.Config.Locale.Default && !slices.Contains(a.Config.Locale.Available, lang) {
		return NotFound("no locale at " + c.R.URL.Path)
	}
	pack, err := a.localePack(topic, lang)
	if err != nil {
		return err
	}
	if pack == nil {
		return NotFound("no translations for " + topic + " in " + lang)
	}
	h := c.W.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", pack.etag)
	http.ServeContent(c.W, c.R, "", time.Time{}, bytes.NewReader(pack.body))
	return nil
}

// localePack is one /_lux_/locale answer.
type localePack struct {
	body []byte
	etag string
}

// localePack builds the answer for topic in lang, nil when the topic has no keys. Production
// keeps each one, as its catalog never changes; development builds it per request from the files
// as they are now.
func (a *App) localePack(topic, lang string) (*localePack, error) {
	id := topic + "/" + lang
	if p, ok := a.localePacks.Load(id); ok {
		return p.(*localePack), nil
	}
	keys := a.locales().Topic(topic, lang)
	if keys == nil {
		return nil, nil
	}
	body, err := MarshalJSON(keys)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	p := &localePack{body: body, etag: `"` + hex.EncodeToString(sum[:8]) + `"`}
	if !a.Config.Dev() {
		a.localePacks.Store(id, p)
	}
	return p, nil
}

// locales is the translation catalog, built from Config.Locale on first use because tests and
// apps set the config after the App exists; development re-reads changed files.
func (a *App) locales() *locale.Catalog {
	a.translationsOnce.Do(func() {
		a.translations = locale.New(a.Config.Locale.Dir, a.Config.Locale.Default, a.Config.Dev())
	})
	return a.translations
}
