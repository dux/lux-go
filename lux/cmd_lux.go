package lux

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
)

// luxCommand is bin/app lux: the tools lux-go gives every app, each in its cmd_lux_<name>.go.
func luxCommand() Command {
	return Command{Name: "lux", Summary: "lux-go tools", Sub: []Command{
		luxRenderCommand(), luxRoutesCommand(), luxAPICommand(), luxDBCommand(), luxConfigCommand(),
		profileCommand(), jobsCommand(), jobCommand(),
	}}
}

// cliUserKey carries the --as user of an in-process request (render, profile) to resolveUser;
// only code in this process can set it, so it is no way in from the network.
type cliUserKey struct{}

var httpMethods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// requestArgs reads the positional [METHOD] PATH [JSON body] of render and profile.
func requestArgs(a Args) (method, target, body string, err error) {
	pos, method := a.Pos(), http.MethodGet
	if len(pos) > 0 && slices.Contains(httpMethods, strings.ToUpper(pos[0])) {
		method, pos = strings.ToUpper(pos[0]), pos[1:]
	}
	switch len(pos) {
	case 2:
		body = pos[1]
		fallthrough
	case 1:
		target = pos[0]
	default:
		return "", "", "", a.Usage()
	}
	return method, target, body, nil
}

// cliUser is the user an --as names, by email or ref; nil for "" (a guest).
func (a *App) cliUser(ctx context.Context, as string) (Model, error) {
	if as == "" {
		return nil, nil
	}
	if a.users == nil {
		return nil, errors.New("--as needs lux.UseUsers")
	}
	u, err := a.lookupUser(ctx, as)
	if err == nil && u == nil {
		err = fmt.Errorf("--as: no user %q", as)
	}
	return u, err
}

// cliTarget splits a PATH or full URL into the host to send to (Config.Host for a path) and the
// request path with its query.
func (a *App) cliTarget(target string, usage error) (host, path string, err error) {
	host = a.Config.Host
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		host, target = u.Scheme+"://"+u.Host, u.RequestURI()
	}
	if !strings.HasPrefix(target, "/") {
		return "", "", fmt.Errorf("%q is not a path\n%w", target, usage)
	}
	base, err := url.Parse(host)
	if err != nil {
		return "", "", err
	}
	return base.Host, target, nil
}

// cliRequest is an in-process request from loopback to host, as user when not nil.
func cliRequest(ctx context.Context, method, host, path, body string, user Model) *http.Request {
	if user != nil {
		ctx = context.WithValue(ctx, cliUserKey{}, user)
	}
	r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	r.Host, r.RemoteAddr = host, "127.0.0.1:1"
	r.Header.Set("Accept", "text/html, application/json")
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

// writeGuard refuses a write outside development and test without --write.
func (a *App) writeGuard(what string, args Args) error {
	if a.Config.Dev() || args.Bool("write") {
		return nil
	}
	return fmt.Errorf("%s may write; in %s add --write", what, a.Config.Env)
}

var (
	optAs    = Opt{Name: "as", Value: "EMAIL", Summary: "signed in as this user (email or ref)"}
	optWrite = Opt{Name: "write", Summary: "allows a write outside development and test"}
)
