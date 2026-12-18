package lux

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"
)

// maxDebugSQL caps a kept query, so an insert of a large body stays one readable line.
const maxDebugSQL = 2000

// Debug reports whether the verbose log is on: every view rendered and every SQL query, printed
// under the request line. It starts from env LUX_DEBUG and is always off in production.
func (a *App) Debug() bool { return a.debug.Load() }

// SetDebug turns the verbose log on or off for the whole process; production ignores on.
func (a *App) SetDebug(on bool) { a.debug.Store(on && a.Config.Dev()) }

func (a *App) initDebug() {
	on, _ := strconv.ParseBool(os.Getenv("LUX_DEBUG"))
	a.SetDebug(on)
}

// debugLog collects the views, SQL and cache lookups of one request in development: the dev menu
// and bin/app lux profile show them, and with the verbose log on serve prints the views and SQL
// under the request line, in one write so concurrent requests do not interleave.
type debugLog struct {
	id      string // the dev menu's request id (X-Lux-Dev)
	print   bool   // the verbose log was on when the request started
	mu      sync.Mutex
	lines   []debugLine
	lookups []cacheLookup
	done    bool // finished: later lines print on their own
}

type debugLine struct {
	kind  string // view or sql
	dur   time.Duration
	text  string // the view file or the query
	at    string // sql: the app file:line that ran it
	count int    // view: consecutive renders folded into this line
	rows  int64  // sql: rows returned or changed
	fill  string // sql: the cache it fills on a miss (row, export), "" for none
	err   string // sql: the error, "" for none
}

// cacheLookup is one read of a cache: row (lux.Load and the session user), export (lux.Cached) or
// app (app.Cache()).
type cacheLookup struct {
	kind, key string
	hit       bool
}

func (l debugLine) String() string {
	s := fmt.Sprintf("%-5s %6.1fms  %s", l.kind, ms(l.dur), l.text)
	if l.err != "" {
		s += "  ERROR " + l.err
	}
	if l.count > 1 {
		s += fmt.Sprintf(" x%d", l.count)
	}
	if l.at != "" {
		s += "  -- " + l.at
	}
	return s
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// view records the render of file; the returned func stops its clock. The line goes in when the
// render starts, so a page comes before the partials it renders.
func (d *debugLog) view(file string) func() {
	start := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.done {
		return func() { d.late(debugLine{kind: "view", text: file, dur: time.Since(start)}) }
	}
	i := len(d.lines)
	d.lines = append(d.lines, debugLine{kind: "view", text: file})
	return func() {
		d.mu.Lock()
		d.lines[i].dur = time.Since(start)
		d.mu.Unlock()
	}
}

func (d *debugLog) add(l debugLine) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.done {
		d.late(l)
		return
	}
	d.lines = append(d.lines, l)
}

func (d *debugLog) lookup(kind, key string, hit bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.done {
		d.lookups = append(d.lookups, cacheLookup{kind: kind, key: key, hit: hit})
	}
}

// late prints a line that came after the request finished (a goroutine the handler started).
func (d *debugLog) late(l debugLine) {
	if d.print {
		writeDebug(l.String() + "\n")
	}
}

// finish ends the collection and returns the lines with repeated renders of one view in a row (a
// partial in a range) folded into one, and the cache lookups; with the verbose log on it prints
// the lines indented under the request line.
func (d *debugLog) finish() ([]debugLine, []cacheLookup) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.done = true
	var folded []debugLine
	for _, l := range d.lines {
		if n := len(folded); l.kind == "view" && n > 0 && folded[n-1].kind == "view" && folded[n-1].text == l.text {
			folded[n-1].dur += l.dur
			folded[n-1].count++
			continue
		}
		l.count = 1
		folded = append(folded, l)
	}
	if d.print && len(folded) > 0 {
		var b strings.Builder
		for _, l := range folded {
			b.WriteString("  " + l.String() + "\n")
		}
		writeDebug(b.String())
	}
	return folded, d.lookups
}

// writeDebug writes to the log package's output, which follows slog.SetDefault, in one call.
func writeDebug(s string) { _, _ = log.Writer().Write([]byte(s)) }

// cacheFillKey marks a query's context as the load of a cache miss: its value is the cache.
type cacheFillKey struct{}

func fillCtx(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, cacheFillKey{}, kind)
}

// recordCache adds a cache read to the request's debugLog, when the request collects one.
func recordCache(ctx context.Context, kind, key string, hit bool) {
	if c, ok := ctx.Value(ctxKey{}).(*Ctx); ok && c.dbg != nil {
		c.dbg.lookup(kind, key, hit)
	}
}

// debugHook adds each SQL query to its request's debugLog, or prints it when it ran outside a
// request (a seed, a job) while the verbose log is on.
type debugHook struct{ a *App }

func (debugHook) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (h debugHook) AfterQuery(ctx context.Context, e *bun.QueryEvent) {
	var d *debugLog
	if c, ok := ctx.Value(ctxKey{}).(*Ctx); ok {
		d = c.dbg
	}
	if d == nil && !h.a.Debug() {
		return
	}
	q := strings.Join(strings.Fields(e.Query), " ")
	if len(q) > maxDebugSQL {
		q = fmt.Sprintf("%s ... (%d bytes)", q[:maxDebugSQL], len(q))
	}
	l := debugLine{kind: "sql", dur: time.Since(e.StartTime), text: q, at: sqlCaller()}
	l.fill, _ = ctx.Value(cacheFillKey{}).(string)
	if e.Err != nil && !errors.Is(e.Err, sql.ErrNoRows) {
		l.err = e.Err.Error()
	}
	if e.Result != nil {
		l.rows, _ = e.Result.RowsAffected()
	}
	if d != nil {
		d.add(l)
	} else {
		writeDebug(l.String() + "\n")
	}
}

// sqlCaller is the file:line of the app code that ran the query: the first frame outside the
// standard library, Bun, pgx and lux, else the first lux frame (a query lux runs on its own).
func sqlCaller() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var inLux string
	for {
		f, more := frames.Next()
		fn := f.Function
		switch {
		case isStdFunc(fn), strings.HasPrefix(fn, "github.com/uptrace/bun"), strings.HasPrefix(fn, "github.com/jackc/"):
		case isLuxFunc(fn):
			if inLux == "" {
				inLux = relPath(f.File) + ":" + strconv.Itoa(f.Line)
			}
		default:
			return relPath(f.File) + ":" + strconv.Itoa(f.Line)
		}
		if !more {
			return inLux
		}
	}
}
