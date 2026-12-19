package lux

import (
	"net/http"
	"strings"
)

// Group is a route tree of its own for the hosts it claims: an app serving several sites from
// one process (a marketing host, a dashboard host, tenant hosts) gives each its group, so a path
// registered on one never answers on another.
type Group struct {
	app      *App
	name     string
	mux      *http.ServeMux
	before   []HandlerFunc
	isolated bool
}

// Group returns the group name, made on first use. It serves the hosts it claims (Subdomain,
// Default) for every path no app route (app.Handle, lux's /api and auth paths) matches.
func (a *App) Group(name string) *Group {
	a.mustNotStart()
	if g := a.groups[name]; g != nil {
		return g
	}
	if a.groups == nil {
		a.groups = map[string]*Group{}
		a.bySub = map[string]*Group{}
	}
	g := &Group{app: a, name: name, mux: http.NewServeMux()}
	a.groups[name] = g
	return g
}

// Subdomain claims hosts under Config.Host's hostname: "" is that host itself (never a host
// outside it), "app" is app.<host>, and "*" is any other subdomain, at any depth. An exact name
// beats "*", which beats Default; a name claimed by two groups panics.
func (g *Group) Subdomain(names ...string) *Group {
	g.app.mustNotStart()
	for _, name := range names {
		if name = strings.ToLower(name); name == "*" {
			g.claim(&g.app.anySub, "subdomain *")
			continue
		}
		slot := g.app.bySub[name]
		g.claim(&slot, "subdomain "+name)
		g.app.bySub[name] = slot
	}
	return g
}

// Default claims every host no group claims by Subdomain: hosts outside Config.Host's hostname
// (custom domains) and unclaimed subdomains.
func (g *Group) Default() *Group {
	g.app.mustNotStart()
	g.claim(&g.app.fallback, "the default")
	return g
}

func (g *Group) claim(slot **Group, what string) {
	if *slot != nil && *slot != g {
		panic("lux: groups " + (*slot).name + " and " + g.name + " both claim " + what)
	}
	*slot = g
}

// Isolated keeps the app routes off the group's hosts: app.Handle routes, lux's /api, auth,
// stream, locale and job viewer paths and /healthcheck answer there as the group's own paths
// (its routes, else its 404), so a host serving outside content (a tenant's site, a custom
// domain) owns every path. app.Before hooks still run.
func (g *Group) Isolated() *Group {
	g.app.mustNotStart()
	g.isolated = true
	return g
}

// Before adds hooks that run, in order, for a request going to this group: after app.Before and
// after no app route matched, ahead of the group's route lookup (so also ahead of its 404 or
// 405). An error answers like a handler error; a hook that writes the answer ends routing.
func (g *Group) Before(hooks ...HandlerFunc) *Group {
	g.app.mustNotStart()
	g.before = append(g.before, hooks...)
	return g
}

// Handle registers h for a Go ServeMux pattern such as "GET /p/{slug}" in this group.
func (g *Group) Handle(pattern string, h HandlerFunc) {
	g.app.mustNotStart()
	g.mux.Handle(pattern, g.app.wrap(h))
	g.app.addRoute(g.name, pattern, callerOutsideLux())
}

func (g *Group) Get(path string, h HandlerFunc) { g.Handle("GET "+path, h) }

func (g *Group) Post(path string, h HandlerFunc) { g.Handle("POST "+path, h) }

// Match registers h on path for each of methods, space separated: Match("GET POST", "/", h).
func (g *Group) Match(methods, path string, h HandlerFunc) {
	for _, m := range strings.Fields(methods) {
		g.Handle(m+" "+path, h)
	}
}

// Group is the name of the group the request host belongs to, "" when no group claims it (or the
// context has no request). lux sets it before the app.Before hooks run; a context it did not
// serve (a test's, with R set) matches its host on the call.
func (c *Ctx) Group() string {
	g := c.group
	if g == nil && c.R != nil {
		g = c.App.hostGroup(c)
	}
	if g == nil {
		return ""
	}
	return g.name
}

// hostGroup is the group claiming the request host: an exact subdomain, then "*" for a subdomain,
// then Default.
func (a *App) hostGroup(c *Ctx) *Group {
	if a.groups == nil {
		return nil
	}
	if sub, own := c.hostSub(); own {
		if g := a.bySub[sub]; g != nil {
			return g
		}
		if sub != "" && a.anySub != nil {
			return a.anySub
		}
	}
	return a.fallback
}

// route answers a request the app.Before hooks left open: an app route when one matches (never
// on an Isolated group's host), else the request's group (its Before hooks, then its route, 404
// or 405), else the app's 404 or 405.
func (a *App) route(c *Ctx, sw *statusWriter) {
	mux := a.mux
	pattern := ""
	if c.group == nil || !c.group.isolated {
		_, pattern = mux.Handler(c.R)
	}
	if pattern == "" && c.group != nil {
		for _, h := range c.group.before {
			if err := h(c); err != nil {
				a.fail(c, err)
				return
			}
			if sw.wrote {
				return
			}
		}
		mux = c.group.mux
		_, pattern = mux.Handler(c.R)
	}
	if pattern == "" {
		// no route matches: the mux answers a bare 404 or 405, which lux renders instead
		if err := serveMiss(c, mux); err != nil {
			a.fail(c, err)
		}
		return
	}
	mux.ServeHTTP(sw, c.R)
}
