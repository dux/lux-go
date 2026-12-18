package lux

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
)

// route is one registered pattern.
type route struct {
	Pattern string // "GET /p/{slug}"
	Group   string // the route group's name, "" for the app's own routes
	Source  string // where it was registered: "./app/code/x.go:12", or "lux" for lux's own
}

func (a *App) addRoute(group, pattern, source string) {
	a.routes = append(a.routes, route{Pattern: pattern, Group: group, Source: source})
}

// mountLux registers one of lux's own routes on the app mux.
func (a *App) mountLux(pattern string, h http.Handler) {
	a.mux.Handle(pattern, h)
	a.addRoute("", pattern, "lux")
}

var routeHelpers sync.Map // function names marked by RouteHelper

// RouteHelper marks the calling function as a route registration helper, like testing's
// t.Helper: bin/app lux routes then shows the line that called the helper, not the line in it.
func RouteHelper() {
	if pc, _, _, ok := runtime.Caller(1); ok {
		if f := runtime.FuncForPC(pc); f != nil {
			routeHelpers.Store(f.Name(), true)
		}
	}
}

// callerOutsideLux is the file:line of the first caller outside this package and the
// RouteHelper functions, relative to the working dir when inside it: the line of the app that
// registered a route.
func callerOutsideLux() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		_, helper := routeHelpers.Load(f.Function)
		if !helper && !strings.HasPrefix(f.Function, "github.com/dux/lux-go/lux.") {
			file := f.File
			if wd, err := os.Getwd(); err == nil {
				if rel, ok := strings.CutPrefix(file, wd+"/"); ok {
					file = "./" + rel
				}
			}
			return file + ":" + strconv.Itoa(f.Line)
		}
		if !more {
			return "lux"
		}
	}
}

func luxRoutesCommand() Command {
	return Command{Name: "routes", Summary: "lists the routes and API actions with where each is registered",
		Opts: []Opt{{Name: "filter", Value: "TEXT", Summary: "only the lines that contain TEXT (any case)"}},
		Run:  func(_ context.Context, app *App, a Args) error { return app.printRoutes(os.Stdout, a.String("filter")) }}
}

// printRoutes writes the routes in registration order, then the API actions by name.
func (a *App) printRoutes(out io.Writer, filter string) error {
	a.Handler() // mounts lux's own routes and the auth actions
	var lines []string
	for _, r := range a.routes {
		method, path, ok := strings.Cut(r.Pattern, " ")
		if !ok {
			method, path = "*", r.Pattern
		}
		where := r.Source
		if r.Group != "" {
			where = "group " + r.Group + "  " + where
		}
		lines = append(lines, method+"\t"+path+"\t"+where)
	}
	names := make([]string, 0, len(a.actions))
	for name := range a.actions {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		act := a.actions[name]
		summary := act.Summary
		if act.Public {
			summary += " (public)"
		}
		lines = append(lines, "POST\t/api/"+name+"\taction  "+summary)
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, line := range lines {
		if filter == "" || strings.Contains(strings.ToLower(line), strings.ToLower(filter)) {
			fmt.Fprintln(w, line)
		}
	}
	return w.Flush()
}
