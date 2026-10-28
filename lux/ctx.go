package lux

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net"
	"net/http"
	"strings"
)

// Ctx is one request (or one job, see App.NewCtx) and the user it runs as.
type Ctx struct {
	App *App
	W   http.ResponseWriter
	R   *http.Request

	// Var holds per-request values for handlers, policies and templates; it is never nil and is
	// shared by the copies AsSystem, AsUser and Tx make. lux sets "current_user" (nil for
	// guests); app.Before hooks fill the rest.
	Var map[string]any

	ctx     context.Context // used when R is nil
	userRef string
	user    Model // loaded lazily from userRef when nil
	system  bool
	tx      *txState // set inside lux.Tx
	sess    *Session // shared by copies; set per request, in memory for NewCtx
}

// setUser makes u the request's user, also as Var["current_user"].
func (c *Ctx) setUser(ref string, u Model) {
	c.userRef, c.user = ref, u
	c.Var["current_user"] = u
}

func (c *Ctx) Context() context.Context {
	if c.R != nil {
		return c.R.Context()
	}
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func (c *Ctx) Param(name string) string { return c.R.PathValue(name) }

// Subdomain is the request host in front of Config.Host's hostname: "acme" on
// acme.lvh.me:3000, "" on the root host or a host outside it.
func (c *Ctx) Subdomain() string {
	host := c.R.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	sub, _ := strings.CutSuffix(host, "."+c.App.baseHost())
	if sub == host {
		return ""
	}
	return sub
}

// UserRef is the current user's ref, "" for guests.
func (c *Ctx) UserRef() string { return c.userRef }

func (c *Ctx) JSON(status int, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.W.WriteHeader(status)
	_, err = c.W.Write(body)
	return err
}

func (c *Ctx) Text(status int, s string) error {
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.W.WriteHeader(status)
	_, err := c.W.Write([]byte(s))
	return err
}

// Render answers 200 with views/<name>.{html,haml,md} inside views/layouts/<first segment of
// name>.{html,haml}. Templates get c as data, the layout also .Content. Everything renders into a
// buffer first, so an error is a clean 500, never half a page.
func (c *Ctx) Render(name string) error {
	page, layout, err := c.App.loadViews(name)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	if err := page.t.Execute(&body, c); err != nil {
		return err
	}
	if page.md {
		// safe mode drops raw HTML; template values are already escaped by html/template
		var html bytes.Buffer
		if err := markdown.Convert(body.Bytes(), &html); err != nil {
			return err
		}
		body = html
	}
	var out bytes.Buffer
	if err := layout.t.Execute(&out, layoutData{Ctx: c, Content: template.HTML(body.String())}); err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.W.WriteHeader(http.StatusOK)
	_, err = c.W.Write(out.Bytes())
	return err
}

// layoutData is what a layout executes with: c plus the rendered page as .Content.
type layoutData struct {
	*Ctx
	Content template.HTML
}

// Redirect answers 302 Found.
func (c *Ctx) Redirect(url string) error {
	http.Redirect(c.W, c.R, url, http.StatusFound)
	return nil
}

// AsSystem returns a copy of c that skips policy checks: auth callbacks, seeds, jobs.
func AsSystem(c *Ctx) *Ctx {
	cp := *c
	cp.system = true
	return &cp
}

// AsUser returns a copy of c acting as user, for jobs and seeds; it sets no cookie (see Login).
func AsUser(c *Ctx, user Model) *Ctx {
	cp := *c
	cp.userRef, cp.user = user.record().Ref, user
	return &cp
}
