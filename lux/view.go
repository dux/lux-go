package lux

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

// view is one parsed template file; md views run through goldmark after executing. dbg is the
// request's verbose log in development, where every render parses its views anew.
type view struct {
	t   *template.Template
	md  bool
	dbg *debugLog
}

var viewName = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)+$`)

var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

// view finds and parses views/<name>.{html,haml,md}; production only looks it up in the views
// loadFiles parsed. dbg (nil when off) gets the renders of the view and of its partials.
func (a *App) view(name string, dbg *debugLog) (*view, error) {
	if !viewName.MatchString(name) {
		return nil, fmt.Errorf("lux: view %q must be <dir>/<name> with no extension, e.g. \"main/about\"", name)
	}
	if a.Config.Dev() {
		return a.parseView(name, dbg)
	}
	if err := a.loadFiles(); err != nil {
		return nil, err
	}
	if v, ok := a.views[name]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("lux: view %s not found in %s at boot", name, a.Config.Views)
}

// loadFiles parses every view and reads every locale file, once: production renders only from
// these, so files replaced under a running process (a deploy's rsync) never mix in. Run calls it
// at boot and fails on an error; production code outside Run loads on first use.
func (a *App) loadFiles() error {
	a.loadOnce.Do(func() {
		if a.loadErr = a.loadViews(); a.loadErr == nil {
			a.loadErr = a.locales().Load()
		}
	})
	return a.loadErr
}

// loadViews parses every <dir>/<name>.{html,haml,md} under Config.Views into a.views; a missing
// dir has none.
func (a *App) loadViews() error {
	root := a.Config.Views
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	names := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := filepath.Ext(path)
		if ext != ".html" && ext != ".haml" && ext != ".md" {
			return nil
		}
		rel, err := filepath.Rel(root, strings.TrimSuffix(path, ext))
		if err != nil {
			return err
		}
		if name := filepath.ToSlash(rel); viewName.MatchString(name) {
			names[name] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	a.views = make(map[string]*view, len(names))
	for name := range names {
		v, err := a.parseView(name, nil)
		if err != nil {
			return err
		}
		a.views[name] = v
	}
	return nil
}

// layout is the view layouts/<name>, which may not be markdown: goldmark's safe mode would strip
// the {{.Content}} HTML.
func (a *App) layout(name string, dbg *debugLog) (*view, error) {
	v, err := a.view("layouts/"+name, dbg)
	if err == nil && v.md {
		return nil, fmt.Errorf("lux: layout %s must be .html or .haml, not .md", name)
	}
	return v, err
}

// parseView parses dir/name.<ext> for the one extension that exists, with the built-in and
// App.Funcs template funcs; its partials report to dbg too.
func (a *App) parseView(name string, dbg *debugLog) (*view, error) {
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
	funcs := template.FuncMap{"partial": a.partial(dbg), "pjaxLayout": pjaxLayout, "cspNonce": cspNonce, "api": a.apiCall}
	maps.Copy(funcs, formTemplateFuncs())
	maps.Copy(funcs, a.funcs)
	t, err := template.New(path).Funcs(funcs).Parse(src)
	if err != nil {
		return nil, err
	}
	return &view{t: t, md: strings.HasSuffix(path, ".md"), dbg: dbg}, nil
}

// exec runs the view with data; a markdown view then goes through goldmark in safe mode, which
// drops raw HTML (template values are already escaped by html/template).
func (v *view) exec(data any) (string, error) {
	if v.dbg != nil {
		defer v.dbg.view(v.t.Name())()
	}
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
