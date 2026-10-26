package lux

import (
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

// view is one parsed template file; md pages run through goldmark after executing.
type view struct {
	t  *template.Template
	md bool
}

var viewName = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)+$`)

var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

// loadViews finds and parses the page and its layout; production caches the pair.
func (a *App) loadViews(name string) (page, layout *view, err error) {
	if !viewName.MatchString(name) {
		return nil, nil, fmt.Errorf("lux: view %q must be <layout>/<path> with no extension, e.g. \"main/about\"", name)
	}
	dev := a.Config.Dev()
	if !dev {
		if pair, ok := a.views.Load(name); ok {
			p := pair.([2]*view)
			return p[0], p[1], nil
		}
	}
	dir := a.Config.Views
	if page, err = findView(dir, name, "html", "haml", "md"); err != nil {
		return nil, nil, err
	}
	// markdown layouts are not allowed: goldmark's safe mode would strip the {{.Content}} HTML
	first, _, _ := strings.Cut(name, "/")
	if layout, err = findView(dir, "layouts/"+first, "html", "haml"); err != nil {
		return nil, nil, err
	}
	if !dev {
		a.views.LoadOrStore(name, [2]*view{page, layout})
	}
	return page, layout, nil
}

// findView parses dir/name.<ext> for the one extension that exists.
func findView(dir, name string, exts ...string) (*view, error) {
	var paths, found []string
	for _, ext := range exts {
		path := filepath.Join(dir, name+"."+ext)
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
	t, err := template.New(path).Parse(src)
	if err != nil {
		return nil, err
	}
	return &view{t: t, md: strings.HasSuffix(path, ".md")}, nil
}
