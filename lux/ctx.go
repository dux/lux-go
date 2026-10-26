package lux

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net/http"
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

// HTML renders t with c as its data, so the template reads {{.Var.title}} or
// {{.Var.current_user.Email}}. A template error answers 500 before anything is written.
func (c *Ctx) HTML(status int, t *template.Template) error {
	var buf bytes.Buffer
	if err := t.Execute(&buf, c); err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.W.WriteHeader(status)
	_, err := c.W.Write(buf.Bytes())
	return err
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
