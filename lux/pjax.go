package lux

import (
	"fmt"
	"html/template"
)

// RenderPage answers a page for fez pjax: the bare view for an XHR that is not a pjax navigation
// (dialogs, partial reloads) or for ?layout=false, else the view in layout. A pjax navigation
// names its mounted layout in X-Pjax-Layout and gets the whole page to swap #main from.
func (c *Ctx) RenderPage(layout, view string) error {
	xhr := c.R.Header.Get("X-Requested-With") == "XMLHttpRequest" && c.R.Header.Get("X-Pjax-Layout") == ""
	if xhr || c.R.URL.Query().Get("layout") == "false" {
		layout = ""
	}
	return c.RenderIn(layout, view)
}

// pjaxLayout is the "pjaxLayout" template func, {{pjaxLayout $ "main"}} in a layout's head: the
// meta tells fez pjax which layout is mounted, the X-Pjax-Layout header which one a response
// carries, so a navigation into another layout loads as a full page instead of morphing into the
// wrong chrome.
func pjaxLayout(data any, name string) (template.HTML, error) {
	var c *Ctx
	switch d := data.(type) {
	case *Ctx:
		c = d
	case layoutData:
		c = d.Ctx
	default:
		return "", fmt.Errorf("lux: pjaxLayout needs the page data ($), got %T", data)
	}
	c.W.Header().Set("X-Pjax-Layout", name)
	return template.HTML(`<meta name="pjax-layout" content="` + template.HTMLEscapeString(name) + `" />`), nil
}
