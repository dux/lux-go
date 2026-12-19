package lux

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// fail answers err. An *Error keeps its status and message. Anything else, a recovered panic
// included, is a 500: logged to slog and the exceptions log, answered with its real message
// outside production and with "internal error" plus the error id in production.
// /api/ gets the JSON envelope, browsers an HTML page (the full debug page for a 500 in
// development), everything else plain text.
func (a *App) fail(c *Ctx, err error) {
	var e *Error
	var ex *exception
	if !errors.As(err, &e) {
		ex = a.newException(c, err)
		a.logException(ex)
		e = &Error{Status: http.StatusInternalServerError, Code: "internal", Message: "internal error", ID: ex.uid[:8]}
		if a.Config.Dev() {
			e.Message = err.Error()
		}
	}
	if sw, ok := c.W.(*statusWriter); ok && sw.wrote {
		return // the handler already started its answer; the log has the error
	}
	switch {
	case strings.HasPrefix(c.R.URL.Path, "/api/") && (c.group == nil || !c.group.isolated):
		writeEnvelope(c.W, e)
	case strings.Contains(c.R.Header.Get("Accept"), "text/html"):
		page := errorPage{Status: e.Status, Title: http.StatusText(e.Status), Message: e.Message, ID: e.ID}
		if ex != nil && a.Config.Dev() {
			page.debug(c, ex)
		}
		var buf bytes.Buffer
		if err := errorTemplate.Execute(&buf, page); err != nil {
			slog.Error("lux: error page", "err", err)
			http.Error(c.W, e.Message, e.Status)
			return
		}
		c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
		c.W.Header().Set("X-Content-Type-Options", "nosniff")
		c.W.WriteHeader(e.Status)
		_, _ = c.W.Write(buf.Bytes())
	default:
		msg := e.Message
		if e.ID != "" {
			msg += " (error id " + e.ID + ")"
		}
		http.Error(c.W, msg, e.Status)
	}
}

// writeEnvelope writes {"ok":false,"error":{...}} with e's status.
func writeEnvelope(w http.ResponseWriter, e *Error) {
	body, _ := MarshalJSON(failure{Error: e})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(e.Status)
	_, _ = w.Write(body)
}

// panicError is a panic recovered by App.serve, with the stack from the panicking frame down.
type panicError struct {
	value  any
	frames []runtime.Frame
}

func (p *panicError) Error() string { return fmt.Sprintf("panic: %v", p.value) }

// panicFrames is the stack of the panic being recovered; call it from the deferred function.
func panicFrames() []runtime.Frame {
	pcs := make([]uintptr, 100)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	var all []runtime.Frame
	for {
		f, more := frames.Next()
		all = append(all, f)
		if !more {
			break
		}
	}
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Function == "runtime.gopanic" {
			all = all[i+1:]
			break
		}
	}
	for len(all) > 1 && strings.HasPrefix(all[0].Function, "runtime.") {
		all = all[1:] // runtime.panicmem, runtime.goPanicIndex, ...
	}
	return all
}

// exception is a 500 as the log, the exceptions file and the dev page see it.
type exception struct {
	err   error
	panic *panicError       // nil for a returned error
	at    *runtime.Frame    // panics: the first app frame
	route string            // "GET /p/{slug}", or method and path when no pattern matched
	uid   string            // dboss fingerprint: same place and kind of failure, same uid
	rec   exceptionRecord   // the exceptions log line
	vars  map[string]string // c.Var as text, for the dev page
}

// exceptionRecord is one line of the exceptions log, the shape dboss ingests (see the dboss
// README, "Exceptions").
type exceptionRecord struct {
	UID         string            `json:"uid"`
	Dump        string            `json:"dump"`
	Message     string            `json:"message"`
	User        string            `json:"user,omitempty"`
	IP          string            `json:"ip,omitempty"`
	Tags        []string          `json:"tags,omitempty"`
	Description string            `json:"description,omitempty"`
	Method      string            `json:"method,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	TS          string            `json:"ts"`
}

// logHeaders are the request headers worth keeping in the log; never Cookie or Authorization.
var logHeaders = []string{"User-Agent", "Referer", "Accept-Language", "Accept", "Content-Type", "X-Requested-With", "CF-IPCountry"}

var luxPkg = reflect.TypeOf(App{}).PkgPath()

func (a *App) newException(c *Ctx, err error) *exception {
	r := c.R
	route := r.Pattern
	if route == "" || strings.HasPrefix(r.URL.Path, "/api/") {
		route = r.Method + " " + r.URL.Path
	}
	ex := newExceptionAt(route, err)
	ex.rec.User = logUser(c)
	ex.rec.IP = c.IP()
	ex.rec.Method = r.Method
	ex.rec.URL = a.scrubURL(Scheme(r) + "://" + r.Host + r.URL.RequestURI())
	for _, name := range logHeaders {
		if v := r.Header.Get(name); v != "" {
			if ex.rec.Headers == nil {
				ex.rec.Headers = map[string]string{}
			}
			if name == "Referer" {
				v = a.scrubURL(v)
			}
			ex.rec.Headers[name] = v
		}
	}
	ex.vars = map[string]string{}
	for k, v := range c.Var {
		ex.vars[k] = truncate(fmt.Sprintf("%+v", v), 300)
	}
	return ex
}

// newExceptionAt is err as an exception of route (a request's route, "job <name>"): its
// fingerprint and the request-free part of its log line.
func newExceptionAt(route string, err error) *exception {
	ex := &exception{err: err, route: route}
	if errors.As(err, &ex.panic) {
		ex.at = appFrame(ex.panic.frames)
		ex.uid = fingerprint(relPath(ex.at.File), ex.at.Line, fmt.Sprintf("%T", ex.panic.value))
	} else {
		// a returned error has no stack: group by where it surfaced and what it says
		ex.uid = fingerprint(maskVariable(route), maskVariable(err.Error()))
	}
	ex.rec = exceptionRecord{
		UID:         ex.uid,
		Dump:        exceptionDump(err),
		Message:     err.Error(),
		Description: route,
		TS:          time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00"),
	}
	if ex.panic != nil {
		ex.rec.Tags = []string{"panic"}
	}
	return ex
}

// exceptionDump is err's message, then a panic's stack or the chain of wrapped errors.
func exceptionDump(err error) string {
	var dump strings.Builder
	dump.WriteString(err.Error())
	var p *panicError
	if errors.As(err, &p) {
		dump.WriteString("\n")
		for _, f := range p.frames {
			fmt.Fprintf(&dump, "\n%s\n\t%s:%d", f.Function, f.File, f.Line)
		}
	} else if chain := errorChain(err); len(chain) > 1 {
		dump.WriteString("\n\n" + strings.Join(chain, "\n"))
	}
	return dump.String()
}

var exceptionsMu sync.Mutex

// logException writes ex to slog and, unless exceptions_log is off, appends it to that file.
func (a *App) logException(ex *exception) {
	args := []any{"id", ex.uid[:8], "route", ex.route, "err", ex.err.Error()}
	if ex.at != nil {
		args = append(args, "at", fmt.Sprintf("%s:%d", relPath(ex.at.File), ex.at.Line))
	}
	slog.Error("lux: internal error", args...)

	path := a.Config.ExceptionsLog
	if path == "" {
		return
	}
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ex.rec); err != nil {
		slog.Error("lux: exceptions log", "err", err)
		return
	}
	exceptionsMu.Lock()
	defer exceptionsMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		slog.Error("lux: exceptions log", "err", err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Error("lux: exceptions log", "err", err)
		return
	}
	// one write per record, so O_APPEND keeps lines from other processes whole
	if _, err := f.Write(line.Bytes()); err != nil {
		slog.Error("lux: exceptions log", "err", err)
	}
	if err := f.Close(); err != nil {
		slog.Error("lux: exceptions log", "err", err)
	}
}

func fingerprint(parts ...any) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var (
	quotedRe   = regexp.MustCompile(`"[^"]*"`)
	variableRe = regexp.MustCompile(`[A-Za-z0-9_-]*[0-9][A-Za-z0-9_-]*`)
)

// maskVariable blanks quoted strings and words with digits (refs, ids, counts), so the same
// failure on different rows gets the same fingerprint.
func maskVariable(s string) string {
	return variableRe.ReplaceAllString(quotedRe.ReplaceAllString(s, `""`), "#")
}

// appFrame is the first frame in app code: not the runtime or standard library and not lux
// itself, else the first frame outside the standard library, else the first frame.
func appFrame(frames []runtime.Frame) *runtime.Frame {
	var outsideStd *runtime.Frame
	for i := range frames {
		fn := frames[i].Function
		if isStdFunc(fn) {
			continue
		}
		if !isLuxFunc(fn) {
			return &frames[i]
		}
		if outsideStd == nil {
			outsideStd = &frames[i]
		}
	}
	if outsideStd != nil {
		return outsideStd
	}
	if len(frames) == 0 {
		return &runtime.Frame{}
	}
	return &frames[0]
}

// isStdFunc: standard library import paths have no dot in their first element ("net/http"),
// module paths do ("github.com/..."); package main is the app.
func isStdFunc(fn string) bool {
	first, _, _ := strings.Cut(fn, "/")
	if !strings.Contains(fn, "/") {
		first, _, _ = strings.Cut(fn, ".")
	}
	return first != "main" && !strings.Contains(first, ".")
}

func isLuxFunc(fn string) bool {
	return strings.HasPrefix(fn, luxPkg+".") || strings.HasPrefix(fn, luxPkg+"/")
}

// relPath is file relative to the working dir when it is inside it.
func relPath(file string) string {
	wd, err := os.Getwd()
	if err != nil || file == "" {
		return file
	}
	if rel, err := filepath.Rel(wd, file); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return file
}

// errorChain is err and every error it wraps, as "type: message"; a level whose message is the
// same as the one above it adds nothing and is left out.
func errorChain(err error) []string {
	var out []string
	prev := ""
	for ; err != nil; err = errors.Unwrap(err) {
		if msg := err.Error(); msg != prev {
			out = append(out, fmt.Sprintf("%T: %s", err, msg))
			prev = msg
		}
	}
	return out
}

// logUser is the user's Email field when the model has one, else the ref. It never loads the
// user, so a failing database does not fail the log too.
func logUser(c *Ctx) string {
	if c.user != nil {
		v := reflect.Indirect(reflect.ValueOf(c.user))
		if f := v.FieldByName("Email"); f.IsValid() && f.Kind() == reflect.String && f.String() != "" {
			return f.String()
		}
	}
	return c.userRef
}

var (
	queryParamRe = regexp.MustCompile(`(^|[?&])([^=&#?]+)=([^&#]*)`)
	// secretParamRe also covers the single-use values of sign-in flows: an OAuth code and state,
	// and an AuthCog callback
	secretParamRe = regexp.MustCompile(`(?i)pass|token|secret|key|auth|sso|otp|card|cvv|code|state|callback`)
)

// SecretParams adds query param names (exact, case-insensitive) whose values the exceptions log
// masks, on top of the built-in credential-like names.
func (a *App) SecretParams(names ...string) {
	a.mustNotStart()
	for _, n := range names {
		a.secretParams = append(a.secretParams, strings.ToLower(n))
	}
}

// scrubURL masks the values of query params whose name looks like a credential or is one of the
// app's SecretParams.
func (a *App) scrubURL(u string) string {
	return queryParamRe.ReplaceAllStringFunc(u, func(m string) string {
		p := queryParamRe.FindStringSubmatch(m)
		if secretParamRe.MatchString(p[2]) || slices.Contains(a.secretParams, strings.ToLower(p[2])) {
			return p[1] + p[2] + "=[FILTERED]"
		}
		return m
	})
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// errorPage is the data of errorTemplate; the fields after ID are set for the dev 500 page only.
type errorPage struct {
	Status  int
	Title   string
	Message string
	ID      string

	Dev     bool
	Where   *sourceSnippet
	Chain   []string
	Frames  []pageFrame
	Request [][2]string
	Headers [][2]string
	Vars    [][2]string
}

type sourceSnippet struct {
	File  string
	Line  int
	Lines []snippetLine
}

type snippetLine struct {
	N    int
	Text string
	Hit  bool
}

type pageFrame struct {
	Function string
	File     string
	Line     int
	App      bool
}

// templateLineRe finds the failing template in html/template errors
// ("template: views/main/a.html:7:12: executing ...") and HAML compile errors
// ("views/main/a.haml: line 7: ...").
var templateLineRe = regexp.MustCompile(`template: ([^:\s]+):(\d+)|([^:\s]+\.haml): line (\d+)`)

// debug fills the dev-only sections: where it broke, the stack, the request and c.Var.
func (p *errorPage) debug(c *Ctx, ex *exception) {
	p.Dev = true
	if ex.at != nil {
		p.Where = readSnippet(ex.at.File, ex.at.Line)
	} else if m := templateLineRe.FindStringSubmatch(ex.err.Error()); m != nil {
		file, line := m[1], m[2]
		if file == "" {
			file, line = m[3], m[4]
		} else if strings.HasSuffix(file, ".haml") {
			line = "0" // compiled HAML is one line, so only the file is known
		}
		n, _ := strconv.Atoi(line)
		p.Where = readSnippet(file, n)
	}
	if chain := errorChain(ex.err); len(chain) > 1 {
		p.Chain = chain
	}
	if ex.panic != nil {
		for _, f := range ex.panic.frames {
			app := (!isStdFunc(f.Function) && !isLuxFunc(f.Function)) || (f.File == ex.at.File && f.Line == ex.at.Line)
			p.Frames = append(p.Frames, pageFrame{Function: f.Function, File: relPath(f.File), Line: f.Line, App: app})
		}
	}
	r := c.R
	p.Request = [][2]string{
		{"Method", r.Method},
		{"URL", Scheme(r) + "://" + r.Host + r.URL.RequestURI()},
		{"Route", ex.route},
		{"User", cmp.Or(ex.rec.User, "guest")},
		{"IP", ex.rec.IP},
	}
	for name, values := range r.Header {
		v := strings.Join(values, ", ")
		if name == "Cookie" || name == "Authorization" {
			v = "[filtered]"
		}
		p.Headers = append(p.Headers, [2]string{name, v})
	}
	sort.Slice(p.Headers, func(i, j int) bool { return p.Headers[i][0] < p.Headers[j][0] })
	for k, v := range ex.vars {
		p.Vars = append(p.Vars, [2]string{k, v})
	}
	sort.Slice(p.Vars, func(i, j int) bool { return p.Vars[i][0] < p.Vars[j][0] })
}

// readSnippet is up to 5 lines on each side of line in file; just the file when line is 0.
func readSnippet(file string, line int) *sourceSnippet {
	s := &sourceSnippet{File: relPath(file), Line: line}
	data, err := os.ReadFile(file)
	if err != nil || line < 1 {
		return s
	}
	lines := strings.Split(string(data), "\n")
	for n := max(1, line-5); n <= min(len(lines), line+5); n++ {
		s.Lines = append(s.Lines, snippetLine{N: n, Text: lines[n-1], Hit: n == line})
	}
	return s
}

var errorTemplate = template.Must(template.New("error").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="robots" content="noindex">
<title>{{.Status}} {{.Title}}</title>
<style>
:root { --bg: #f6f7f9; --panel: #ffffff; --fg: #1f2328; --muted: #6b7280; --border: #e3e6ea; --accent: #2563eb; --code: #f1f3f5; --hit: #fff3cd; --error: #c62828; }
@media (prefers-color-scheme: dark) {
  :root { --bg: #0d1117; --panel: #161b22; --fg: #e6edf3; --muted: #8b949e; --border: #30363d; --accent: #4493f8; --code: #1f2630; --hit: #3d3214; --error: #f47067; }
}
* { box-sizing: border-box; }
body { margin: 0; background: var(--bg); color: var(--fg); font: 15px/1.6 -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif; }
a { color: var(--accent); text-decoration: none; }
a:hover { text-decoration: underline; }
main { max-width: 560px; margin: 12vh auto 48px; padding: 32px 36px; background: var(--panel); border: 1px solid var(--border); border-radius: 10px; }
main.dev { max-width: 1040px; margin-top: 32px; }
main > :last-child { margin-bottom: 0; }
.status { margin: 0 0 4px; color: var(--muted); font-size: 13px; font-weight: 600; letter-spacing: .04em; text-transform: uppercase; }
.dev .status { color: var(--error); }
h1 { margin: 0 0 12px; font-size: 22px; line-height: 1.35; white-space: pre-wrap; overflow-wrap: anywhere; }
.dev h1 { font: 600 17px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
p { margin: 0 0 12px; }
.id { color: var(--muted); font-size: 13px; }
code, pre { font: 13px/1.55 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
.id code { background: var(--code); border-radius: 4px; padding: 1px 5px; }
section { margin-top: 28px; }
h2 { margin: 0 0 8px; font-size: 13px; color: var(--muted); font-weight: 600; letter-spacing: .04em; text-transform: uppercase; }
pre.src { margin: 0; padding: 8px 0; background: var(--code); border-radius: 6px; overflow-x: auto; }
pre.src span { display: block; padding: 0 12px; white-space: pre; }
pre.src span.hit { background: var(--hit); }
pre.src i { display: inline-block; width: 3.5em; color: var(--muted); font-style: normal; user-select: none; }
ol { margin: 0; padding-left: 22px; }
ol.stack li { color: var(--muted); padding: 2px 0; }
ol.stack li.app { color: var(--fg); }
ol.stack li.app code { font-weight: 600; }
ol.stack span { display: block; font-size: 12px; overflow-wrap: anywhere; }
dl { display: grid; grid-template-columns: 220px 1fr; gap: 4px 16px; margin: 0; }
.where { margin: 0 0 8px; }
.where code { font-weight: 600; }
dt { color: var(--muted); overflow-wrap: anywhere; }
dd { margin: 0; overflow-wrap: anywhere; }
dl.mono dd { font: 13px/1.55 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
</style>
</head>
<body>
<main{{if .Dev}} class="dev"{{end}}>
<p class="status">{{.Status}} {{.Title}}</p>
<h1>{{.Message}}</h1>
{{- if .ID}}
<p class="id">error id <code>{{.ID}}</code></p>
{{- end}}
{{- if .Dev}}
{{- with .Where}}
<section>
<h2>Where</h2>
<p class="where"><code>{{.File}}{{if .Line}}:{{.Line}}{{end}}</code></p>
{{- with .Lines}}
<pre class="src">{{range .}}<span{{if .Hit}} class="hit"{{end}}><i>{{.N}}</i>{{.Text}}</span>{{end}}</pre>
{{- end}}
</section>
{{- end}}
{{- with .Chain}}
<section>
<h2>Error chain</h2>
<ol>{{range .}}<li><code>{{.}}</code></li>{{end}}</ol>
</section>
{{- end}}
{{- with .Frames}}
<section>
<h2>Stack</h2>
<ol class="stack">{{range .}}<li{{if .App}} class="app"{{end}}><code>{{.Function}}</code><span>{{.File}}:{{.Line}}</span></li>{{end}}</ol>
</section>
{{- end}}
<section>
<h2>Request</h2>
<dl>{{range .Request}}<dt>{{index . 0}}</dt><dd>{{index . 1}}</dd>{{end}}</dl>
</section>
{{- with .Headers}}
<section>
<h2>Headers</h2>
<dl class="mono">{{range .}}<dt>{{index . 0}}</dt><dd>{{index . 1}}</dd>{{end}}</dl>
</section>
{{- end}}
{{- with .Vars}}
<section>
<h2>Vars</h2>
<dl class="mono">{{range .}}<dt>{{index . 0}}</dt><dd>{{index . 1}}</dd>{{end}}</dl>
</section>
{{- end}}
{{- else}}
<p><a href="/">Back to the home page</a></p>
{{- end}}
</main>
</body>
</html>
`))
