package lux

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
)

func luxAPICommand() Command {
	return Command{Name: "api", Args: "[ACTION] [JSON params]",
		Summary: "calls an API action and prints its JSON reply; without ACTION lists the actions",
		Opts:    []Opt{optAs, optWrite},
		Run:     func(ctx context.Context, app *App, a Args) error { return runAPI(ctx, app, a, os.Stdout) }}
}

// runAPI is bin/app lux api: the action runs through CallAPI, with every check of
// POST /api/<action> (APIBefore hooks, policies, params), as the --as user or a guest.
func runAPI(ctx context.Context, a *App, args Args, out io.Writer) error {
	a.Handler() // registers the auth actions
	switch len(args.Pos()) {
	case 0:
		return a.printActions(out)
	case 1, 2:
	default:
		return args.Usage()
	}
	name := args.Arg(0)
	if _, ok := a.actions[name]; !ok {
		return fmt.Errorf("unknown action %q, see bin/app lux api", name)
	}
	if err := a.writeGuard("api: an action", args); err != nil {
		return err
	}
	params := json.RawMessage(args.Arg(1))
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	if !json.Valid(params) {
		return fmt.Errorf("api: the params are not valid JSON\n%w", args.Usage())
	}
	user, err := a.cliUser(ctx, args.String("as"))
	if err != nil {
		return err
	}
	c := a.NewCtx(ctx)
	host, _, err := a.cliTarget("/api/"+name, args.Usage())
	if err != nil {
		return err
	}
	c.R, c.W = cliRequest(ctx, http.MethodPost, host, "/api/"+name, "", nil), httptest.NewRecorder()
	if user != nil {
		c = AsUser(c, user)
	}
	res, err := a.CallAPI(c, name, params)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(res)
}

// printActions lists the actions by name with their params (* required) and summary.
func (a *App) printActions(out io.Writer) error {
	names := make([]string, 0, len(a.actions))
	for name := range a.actions {
		names = append(names, name)
	}
	slices.Sort(names)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, name := range names {
		act := a.actions[name]
		var params []string
		for _, p := range act.params {
			s := p.Name
			if p.Required {
				s += "*"
			}
			params = append(params, s)
		}
		summary := act.Summary
		if act.Public {
			summary += " (public)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", name, strings.Join(params, " "), summary)
	}
	return w.Flush()
}
