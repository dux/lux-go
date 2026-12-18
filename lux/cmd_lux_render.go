package lux

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"
)

func luxRenderCommand() Command {
	return Command{Name: "render", Args: "[METHOD] PATH [JSON body]",
		Summary: "runs one request through the app and prints the page, or the JSON reply indented",
		Opts:    []Opt{optAs, {Name: "info", Summary: "prints status, time and headers instead of the body"}, optWrite},
		Run:     func(ctx context.Context, app *App, a Args) error { return runRender(ctx, app, a, os.Stdout) }}
}

// runRender is bin/app lux render: an in-process request through the whole app, like a browser
// request from loopback. A status of 400 or more prints the body and fails.
func runRender(ctx context.Context, a *App, args Args, out io.Writer) error {
	method, target, body, err := requestArgs(args)
	if err != nil {
		return err
	}
	if method != http.MethodGet && method != http.MethodHead {
		if err := a.writeGuard("render: a "+method, args); err != nil {
			return err
		}
	}
	host, path, err := a.cliTarget(target, args.Usage())
	if err != nil {
		return err
	}
	user, err := a.cliUser(ctx, args.String("as"))
	if err != nil {
		return err
	}
	rec := httptest.NewRecorder()
	start := time.Now()
	a.Handler().ServeHTTP(rec, cliRequest(ctx, method, host, path, body, user))
	took := time.Since(start)
	if args.Bool("info") {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		info := map[string]any{"method": method, "path": path, "status": rec.Code, "ms": took.Milliseconds(),
			"bytes": rec.Body.Len(), "headers": rec.Result().Header}
		if err := enc.Encode(info); err != nil {
			return err
		}
	} else if err := writeBody(out, rec); err != nil {
		return err
	}
	if rec.Code >= 400 {
		return fmt.Errorf("render: %s %s answered %d", method, path, rec.Code)
	}
	return nil
}

// writeBody writes a JSON body indented and any other as it is, ending in a newline.
func writeBody(out io.Writer, rec *httptest.ResponseRecorder) error {
	body := rec.Body.Bytes()
	if strings.Contains(rec.Header().Get("Content-Type"), "json") {
		var buf bytes.Buffer
		if json.Indent(&buf, body, "", "  ") == nil {
			body = buf.Bytes()
		}
	}
	if _, err := out.Write(body); err != nil {
		return err
	}
	if len(body) > 0 && body[len(body)-1] != '\n' {
		_, err := io.WriteString(out, "\n")
		return err
	}
	return nil
}
