package lux

import (
	"slices"
	"strings"

	"github.com/dux/lux-go/lux/locale"
)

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

// locales is the translation catalog, built from Config.Locale on first use because tests and
// apps set the config after the App exists; development re-reads changed files.
func (a *App) locales() *locale.Catalog {
	a.translationsOnce.Do(func() {
		a.translations = locale.New(a.Config.Locale.Dir, a.Config.Locale.Default, a.Config.Dev())
	})
	return a.translations
}
