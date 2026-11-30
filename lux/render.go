package lux

import (
	"fmt"
	"html/template"
	"io"
	"maps"
	"net/http"
	"strings"
)

// Funcs adds template funcs to every view, layout and partial; a name already taken replaces
// the earlier func, built-ins included. Call it before Run.
func (a *App) Funcs(funcs template.FuncMap) {
	a.mustNotStart()
	if a.funcs == nil {
		a.funcs = template.FuncMap{}
	}
	maps.Copy(a.funcs, funcs)
}

// partial is the "partial" template func: {{partial "shared/card" .}} renders views/shared/card
// with the given data, reporting to dbg (nil when the verbose log is off).
func (a *App) partial(dbg *debugLog) func(name string, data any) (template.HTML, error) {
	return func(name string, data any) (template.HTML, error) {
		v, err := a.view(name, dbg)
		if err != nil {
			return "", err
		}
		out, err := v.exec(data)
		return template.HTML(out), err
	}
}

// Render answers 200 with views/<name>.{html,haml,md} inside views/layouts/<first segment of
// name>.{html,haml}: c.Render("main/about") is c.RenderIn("main", "main/about").
func (c *Ctx) Render(name string) error {
	layout, _, _ := strings.Cut(name, "/")
	return c.RenderIn(layout, name)
}

// RenderIn answers 200 with views/<name> inside views/layouts/<layout>, or alone when layout is
// "". Everything renders into a buffer first, so an error is a clean 500, never half a page.
func (c *Ctx) RenderIn(layout, name string) error {
	return c.RenderStatus(http.StatusOK, layout, name)
}

// RenderStatus is RenderIn with another status, for a login wall's 403 or an app's error pages.
func (c *Ctx) RenderStatus(status int, layout, name string) error {
	out, err := c.RenderString(layout, name)
	if err != nil {
		return err
	}
	if c.dbg != nil && c.dbg.id != "" {
		out = devInject(c, out)
	}
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.W.WriteHeader(status)
	_, err = io.WriteString(c.W, out)
	return err
}

// RenderString renders views/<name> inside views/layouts/<layout> ("" = none) and returns the
// HTML, for mail bodies and other output that is not the response; it works on App.NewCtx
// contexts. Views get c as data, the layout also the page as .Content.
func (c *Ctx) RenderString(layout, name string) (string, error) {
	page, err := c.App.view(name, c.dbg)
	if err != nil {
		return "", err
	}
	var lv *view
	if layout != "" {
		if lv, err = c.App.layout(layout, c.dbg); err != nil {
			return "", err
		}
	}
	body, err := page.exec(c)
	if err != nil || lv == nil {
		return body, err
	}
	return lv.exec(layoutData{Ctx: c, Content: template.HTML(body)})
}

// layoutData is what a layout executes with: c plus the rendered page as .Content.
type layoutData struct {
	*Ctx
	Content template.HTML
}

// PageCtx is the request of a template's page data ($): c in a page, the layout's data in a
// layout, for an app's template funcs that need the request. fn names the func asking, for the
// error.
func PageCtx(data any, fn string) (*Ctx, error) {
	switch d := data.(type) {
	case *Ctx:
		return d, nil
	case layoutData:
		return d.Ctx, nil
	}
	return nil, fmt.Errorf("lux: %s needs the page data ($), got %T", fn, data)
}
