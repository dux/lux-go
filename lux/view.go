package lux

import (
	"bytes"
	"fmt"
	"html/template"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

// view is one parsed template file; md views run through goldmark after executing.
type view struct {
	t  *template.Template
	md bool
}

var viewName = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)+$`)

var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

// view finds and parses views/<name>.{html,haml,md}; production parses each file once.
func (a *App) view(name string) (*view, error) {
	if !viewName.MatchString(name) {
		return nil, fmt.Errorf("lux: view %q must be <dir>/<name> with no extension, e.g. \"main/about\"", name)
	}
	dev := a.Config.Dev()
	if !dev {
		if v, ok := a.views.Load(name); ok {
			return v.(*view), nil
		}
	}
	v, err := a.parseView(name)
	if err != nil {
		return nil, err
	}
	if !dev {
		a.views.LoadOrStore(name, v)
	}
	return v, nil
}

// layout is the view layouts/<name>, which may not be markdown: goldmark's safe mode would strip
// the {{.Content}} HTML.
func (a *App) layout(name string) (*view, error) {
	v, err := a.view("layouts/" + name)
	if err == nil && v.md {
		return nil, fmt.Errorf("lux: layout %s must be .html or .haml, not .md", name)
	}
	return v, err
}

// parseView parses dir/name.<ext> for the one extension that exists, with the built-in and
// App.Funcs template funcs.
func (a *App) parseView(name string) (*view, error) {
	var paths, found []string
	for _, ext := range []string{"html", "haml", "md"} {
		path := filepath.Join(a.Config.Views, name+"."+ext)
		paths = append(paths, path)
		if _, err := os.Stat(path); err == nil {
			found = append(found, path)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("lux: view %s not found, looked for %s", name, strings.Join(paths, ", "))
	case 1:
	default:
		return nil, fmt.Errorf("lux: view %s is ambiguous: %s", name, strings.Join(found, ", "))
	}
	path := found[0]
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	src := string(data)
	if strings.HasSuffix(path, ".haml") {
		if src, err = compileHAML(src); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	funcs := template.FuncMap{"partial": a.partial, "pjaxLayout": pjaxLayout, "cspNonce": cspNonce}
	maps.Copy(funcs, a.funcs)
	t, err := template.New(path).Funcs(funcs).Parse(src)
	if err != nil {
		return nil, err
	}
	return &view{t: t, md: strings.HasSuffix(path, ".md")}, nil
}

// exec runs the view with data; a markdown view then goes through goldmark in safe mode, which
// drops raw HTML (template values are already escaped by html/template).
func (v *view) exec(data any) (string, error) {
	var out bytes.Buffer
	if err := v.t.Execute(&out, data); err != nil {
		return "", err
	}
	if !v.md {
		return out.String(), nil
	}
	var html bytes.Buffer
	if err := markdown.Convert(out.Bytes(), &html); err != nil {
		return "", err
	}
	return html.String(), nil
}
