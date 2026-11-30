package lux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
)

// A request profile: what a request rendered, the SQL it ran grouped by shape with the labels
// that point at caching and batching work, and its cache hits and misses. The dev menu shows it
// for browser requests; bin/app profile runs a request in process, twice for a GET so the second
// run shows a warm cache, and can add EXPLAIN ANALYZE per SELECT shape.

// nPlusOne is how many runs of one shape from one app line make it an N+1.
const nPlusOne = 3

// maxMissedKeys caps the missed keys a profile lists per cache.
const maxMissedKeys = 20

// devGroup is the queries of one shape: the SQL with every literal value as ?.
type devGroup struct {
	Shape   string      `json:"shape"`
	Example string      `json:"example"` // the first query of the shape, with its values
	Count   int         `json:"count"`
	MS      float64     `json:"ms"`
	MaxMS   float64     `json:"max_ms"`
	Rows    int64       `json:"rows"`
	Dups    int         `json:"dups"` // runs that repeated an earlier query exactly, values included
	Callers []devCaller `json:"callers"`
	Fill    string      `json:"fill,omitempty"` // the cache these queries load on a miss
	Labels  []string    `json:"labels"`
	Error   string      `json:"error,omitempty"`
	Explain *devExplain `json:"explain,omitempty"`
}

type devCaller struct {
	At    string `json:"at"`
	Count int    `json:"count"`
}

// devCacheStat is the reads of one cache: row, export or app.
type devCacheStat struct {
	Kind   string   `json:"kind"`
	Hits   int      `json:"hits"`
	Misses int      `json:"misses"`
	Missed []string `json:"missed"` // the first missed keys
}

// devExplain is Postgres' own account of a SELECT shape's example query.
type devExplain struct {
	MS     float64  `json:"ms"` // execution time, without the network and planning
	Issues []string `json:"issues"`
	Error  string   `json:"error,omitempty"`
}

// The labels of a group:
//
//	miss    every query loads a cache miss (row or export): on a warm run, a key that keeps missing
//	n+1     nPlusOne or more runs from one app line: batch them (lux.Load, cache.FetchMulti)
//	dup     the same query, values included, ran more than once: keep the first result
//	by-ref  one row by ref outside the row cache: load it with lux.Load
var byRefShape = regexp.MustCompile(`^SELECT .+ FROM "\w+" AS "\w+" WHERE \((?:"\w+"\.)?"?ref"? = \?\)(?: LIMIT \?)?$`)

// sqlShape is q with its literals as ?: strings (” escapes included), numbers, and lists of
// them folded into one (?...).
func sqlShape(q string) string {
	var b strings.Builder
	b.Grow(len(q))
	for i := 0; i < len(q); i++ {
		ch := q[i]
		switch {
		case ch == '\'':
			for i++; i < len(q); i++ {
				if q[i] == '\'' {
					if i+1 < len(q) && q[i+1] == '\'' {
						i++
						continue
					}
					break
				}
			}
			b.WriteByte('?')
		case ch == '"':
			j := strings.IndexByte(q[i+1:], '"')
			if j < 0 {
				b.WriteString(q[i:])
				i = len(q)
				continue
			}
			b.WriteString(q[i : i+j+2])
			i += j + 1
		case ch >= '0' && ch <= '9' && (i == 0 || !isIdentByte(q[i-1])):
			for i+1 < len(q) && (q[i+1] >= '0' && q[i+1] <= '9' || q[i+1] == '.') {
				i++
			}
			b.WriteByte('?')
		default:
			b.WriteByte(ch)
		}
	}
	return foldLists.ReplaceAllString(b.String(), "${1}?...${2}")
}

var foldLists = regexp.MustCompile(`([(\[])\?(?:, \?)+([)\]])`)

func isIdentByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// buildSQL groups the SQL lines by shape, labelled, the most time first, and lists every query
// in run order with the labels of its shape.
func buildSQL(lines []debugLine) ([]devGroup, []devQuery) {
	type acc struct {
		g       devGroup
		texts   map[string]bool
		callers map[string]int
		fills   int
	}
	byShape := map[string]*acc{}
	var order []*acc
	queries := []devQuery{}
	var shapes []*acc // per query, its shape
	for _, l := range lines {
		if l.kind != "sql" {
			continue
		}
		shape := sqlShape(l.text)
		a := byShape[shape]
		if a == nil {
			a = &acc{g: devGroup{Shape: shape, Example: l.text}, texts: map[string]bool{}, callers: map[string]int{}}
			byShape[shape] = a
			order = append(order, a)
		}
		g := &a.g
		g.Count++
		g.MS += ms(l.dur)
		g.MaxMS = max(g.MaxMS, ms(l.dur))
		g.Rows += l.rows
		if a.texts[l.text] {
			g.Dups++
		}
		a.texts[l.text] = true
		a.callers[l.at]++
		if l.fill != "" {
			a.fills++
			g.Fill = l.fill
		}
		if l.err != "" && g.Error == "" {
			g.Error = l.err
		}
		queries = append(queries, devQuery{SQL: l.text, MS: ms(l.dur), Rows: l.rows, At: l.at, Fill: l.fill, Error: l.err})
		shapes = append(shapes, a)
	}
	groups := make([]devGroup, 0, len(order))
	for _, a := range order {
		g := &a.g
		for at, n := range a.callers {
			g.Callers = append(g.Callers, devCaller{At: at, Count: n})
		}
		slices.SortFunc(g.Callers, func(x, y devCaller) int { return y.Count - x.Count })
		g.Labels = []string{}
		if a.fills == g.Count {
			g.Labels = append(g.Labels, "miss")
		} else {
			g.Fill = ""
		}
		if g.Callers[0].Count >= nPlusOne {
			g.Labels = append(g.Labels, "n+1")
		}
		if g.Dups > 0 {
			g.Labels = append(g.Labels, "dup")
		}
		if a.fills == 0 && byRefShape.MatchString(g.Shape) {
			g.Labels = append(g.Labels, "by-ref")
		}
		groups = append(groups, *g)
	}
	for i, a := range shapes {
		queries[i].Labels = a.g.Labels
	}
	slices.SortStableFunc(groups, func(x, y devGroup) int {
		switch {
		case x.MS > y.MS:
			return -1
		case x.MS < y.MS:
			return 1
		}
		return 0
	})
	return groups, queries
}

// buildCacheStats counts the cache reads by cache, in the order row, export, app.
func buildCacheStats(lookups []cacheLookup) []devCacheStat {
	var stats []devCacheStat
	for _, kind := range []string{"row", "export", "app"} {
		st := devCacheStat{Kind: kind, Missed: []string{}}
		seen := false
		for _, l := range lookups {
			if l.kind != kind {
				continue
			}
			seen = true
			if l.hit {
				st.Hits++
				continue
			}
			st.Misses++
			if len(st.Missed) < maxMissedKeys {
				st.Missed = append(st.Missed, l.key)
			}
		}
		if seen {
			stats = append(stats, st)
		}
	}
	return stats
}

// devReport is a profile as bin/app profile prints it: a request, and for a GET the run before
// it, on a cold cache.
type devReport struct {
	*devRecord
	Cold *devRunSummary `json:"cold,omitempty"`
	Note string         `json:"note,omitempty"`
}

type devRunSummary struct {
	SQL    int     `json:"sql"`
	SQLMS  float64 `json:"sql_ms"`
	Misses int     `json:"misses"`
}

func summarize(rec *devRecord) *devRunSummary {
	s := &devRunSummary{SQL: rec.SQL, SQLMS: rec.SQLMS}
	for _, c := range rec.Cache {
		s.Misses += c.Misses
	}
	return s
}

// text is the report for a terminal; md the same for an issue or an agent, with the example
// queries of the groups worth a look.
func (r devReport) text(md bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	rec := r.devRecord
	who := "guest"
	if rec.User != "" {
		who = rec.User
	}
	if md {
		line("## %s %s", rec.Method, rec.Path)
		line("")
	}
	line("%s %s  %d  %.1fms  as %s", rec.Method, rec.Path, rec.Status, rec.MS, who)
	sql := fmt.Sprintf("sql %d queries %.1fms in %d shapes", rec.SQL, rec.SQLMS, len(rec.Groups))
	if r.Cold != nil {
		sql += fmt.Sprintf("  (cold run: %d queries %.1fms, %d cache misses)", r.Cold.SQL, r.Cold.SQLMS, r.Cold.Misses)
	}
	line("%s", sql)
	if len(rec.Cache) > 0 {
		var parts []string
		for _, c := range rec.Cache {
			parts = append(parts, fmt.Sprintf("%s %d hit %d miss", c.Kind, c.Hits, c.Misses))
		}
		line("cache %s", strings.Join(parts, ", "))
	}
	if r.Note != "" {
		line("note: %s", r.Note)
	}
	if len(rec.Groups) > 0 {
		line("")
		if md {
			line("| labels | runs | ms | shape | at |")
			line("| --- | --- | --- | --- | --- |")
		} else {
			line("SQL by total time")
		}
		for _, g := range rec.Groups {
			at := ""
			if len(g.Callers) > 0 {
				at = g.Callers[0].At
				if len(g.Callers) > 1 {
					at += fmt.Sprintf(" (+%d)", len(g.Callers)-1)
				}
			}
			extra := ""
			if g.Explain.notable() {
				extra = "  " + g.Explain.summary()
			}
			if g.Error != "" {
				extra += "  ERROR " + g.Error
			}
			if md {
				line("| %s | %d | %.1f | `%s`%s | `%s` |", strings.Join(g.Labels, " "), g.Count, g.MS, cut(g.Shape, 300), extra, at)
				continue
			}
			line("  %-12s %4dx %7.1fms  %s  -- %s%s", strings.Join(g.Labels, " "), g.Count, g.MS, cut(g.Shape, 160), at, extra)
		}
	}
	for _, c := range rec.Cache {
		if len(c.Missed) == 0 {
			continue
		}
		line("")
		line("%s cache misses: %s", c.Kind, strings.Join(c.Missed, ", "))
	}
	if len(rec.Views) > 0 {
		line("")
		line("views")
		for _, v := range rec.Views {
			count := ""
			if v.Count > 1 {
				count = fmt.Sprintf(" x%d", v.Count)
			}
			line("  %7.1fms  %s%s", v.MS, v.File, count)
		}
	}
	if md {
		r.mdExamples(&b)
		r.mdQueries(&b)
	}
	return b.String()
}

// mdExamples lists the full example query of the labelled or explained groups.
func (r devReport) mdExamples(b *strings.Builder) {
	first := true
	for _, g := range r.Groups {
		if len(g.Labels) == 0 && !g.Explain.notable() {
			continue
		}
		if first {
			b.WriteString("\n### Queries to look at\n")
			first = false
		}
		var callers []string
		for _, c := range g.Callers {
			callers = append(callers, fmt.Sprintf("`%s` x%d", c.At, c.Count))
		}
		fmt.Fprintf(b, "\n%s, %d runs, %.1fms, from %s\n\n```sql\n%s\n```\n", strings.Join(g.Labels, " "), g.Count, g.MS, strings.Join(callers, ", "), g.Example)
		if g.Explain.notable() {
			fmt.Fprintf(b, "\nEXPLAIN: %s\n", g.Explain.summary())
		}
	}
}

// mdQueries lists every query in run order with its stats: the order shows where an N+1 loop or
// a repeat starts.
func (r devReport) mdQueries(b *strings.Builder) {
	if len(r.Queries) == 0 {
		return
	}
	b.WriteString("\n### Queries in run order\n")
	first := make(map[string]int, len(r.Queries))
	for i, q := range r.Queries {
		notes := []string{fmt.Sprintf("%.1fms", q.MS), fmt.Sprintf("%d rows", q.Rows), "from `" + q.At + "`"}
		notes = append(notes, q.Labels...)
		if q.Fill != "" {
			notes = append(notes, "fills the "+q.Fill+" cache")
		}
		if n, ok := first[q.SQL]; ok {
			notes = append(notes, fmt.Sprintf("same as #%d", n))
		} else {
			first[q.SQL] = i + 1
		}
		if q.Error != "" {
			notes = append(notes, "ERROR "+q.Error)
		}
		fmt.Fprintf(b, "\n#%d %s\n\n```sql\n%s\n```\n", i+1, strings.Join(notes, ", "), q.SQL)
	}
}

// slowExplainMS is the execution time from which an explained query is shown without issues.
const slowExplainMS = 1.0

// notable: the plan found an issue, failed, or the query took slowExplainMS or more.
func (e *devExplain) notable() bool {
	return e != nil && (len(e.Issues) > 0 || e.Error != "" || e.MS >= slowExplainMS)
}

func (e *devExplain) summary() string {
	if e.Error != "" {
		return "[explain failed: " + e.Error + "]"
	}
	s := fmt.Sprintf("[pg %.1fms", e.MS)
	if len(e.Issues) > 0 {
		s += ": " + strings.Join(e.Issues, "; ")
	}
	return s + "]"
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// planNode is one node of EXPLAIN (FORMAT JSON).
type planNode struct {
	Type       string     `json:"Node Type"`
	Relation   string     `json:"Relation Name"`
	PlanRows   float64    `json:"Plan Rows"`
	ActualRows float64    `json:"Actual Rows"`
	Loops      float64    `json:"Actual Loops"`
	Removed    float64    `json:"Rows Removed by Filter"`
	SortSpace  string     `json:"Sort Space Type"`
	Plans      []planNode `json:"Plans"`
}

// Thresholds of the EXPLAIN issues.
const (
	seqScanRows   = 1000 // rows a sequential scan reads before it is worth an index
	estimateRatio = 10   // planner estimate off by this factor
	estimateRows  = 100  // ... on at least this many rows
	manyLoops     = 1000 // a node run this often is an N+1 inside the query
)

// explain runs EXPLAIN (ANALYZE, BUFFERS) on query in a transaction it rolls back: ANALYZE runs
// the query, so only plain SELECTs are explained.
func (a *App) explain(ctx context.Context, query string) *devExplain {
	upper := strings.ToUpper(query)
	if !strings.HasPrefix(upper, "SELECT ") || strings.Contains(upper, " FOR UPDATE") || strings.Contains(upper, " FOR SHARE") {
		return nil
	}
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return &devExplain{Error: err.Error()}
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var raw string
	if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query).Scan(&raw); err != nil {
		return &devExplain{Error: err.Error()}
	}
	var out []struct {
		Plan planNode `json:"Plan"`
		MS   float64  `json:"Execution Time"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out) == 0 {
		return &devExplain{Error: "unreadable plan"}
	}
	e := &devExplain{MS: out[0].MS, Issues: []string{}}
	e.walk(out[0].Plan)
	return e
}

func (e *devExplain) walk(n planNode) {
	name := n.Type
	if n.Relation != "" {
		name += " on " + n.Relation
	}
	loops := max(n.Loops, 1)
	if n.Type == "Seq Scan" {
		if read := (n.ActualRows + n.Removed) * loops; read >= seqScanRows {
			issue := fmt.Sprintf("%s reads %.0f rows", name, read)
			if n.Removed > 0 {
				issue += fmt.Sprintf(" to return %.0f", n.ActualRows*loops)
			}
			e.Issues = append(e.Issues, issue)
		}
	}
	if n.ActualRows >= estimateRows && (n.PlanRows*estimateRatio < n.ActualRows || n.ActualRows*estimateRatio < n.PlanRows) {
		e.Issues = append(e.Issues, fmt.Sprintf("%s: estimated %.0f rows, got %.0f", name, n.PlanRows, n.ActualRows))
	}
	if n.Loops >= manyLoops {
		e.Issues = append(e.Issues, fmt.Sprintf("%s runs %.0f times", name, n.Loops))
	}
	if n.SortSpace == "Disk" {
		e.Issues = append(e.Issues, name+" sorts on disk")
	}
	for _, child := range n.Plans {
		e.walk(child)
	}
}

// profileKey carries the record a profiled request fills (bin/app profile).
type profileKey struct{}

var profileUsage = "usage: bin/app profile [METHOD] PATH [JSON body] [--as EMAIL] [--explain] [--json]"

// runProfile is the profile command.
func runProfile(ctx context.Context, a *App, args []string, out io.Writer) error {
	if !a.Config.Dev() {
		return fmt.Errorf("profile: refused in %s, it is for development", a.Config.Env)
	}
	method, target, body, as := http.MethodGet, "", "", ""
	var explain, asJSON bool
	var pos []string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "--as":
			if i+1 == len(args) {
				return errors.New(profileUsage)
			}
			i++
			as = args[i]
		case "--explain":
			explain = true
		case "--json":
			asJSON = true
		default:
			if strings.HasPrefix(arg, "--") {
				return fmt.Errorf("profile: unknown flag %s\n%s", arg, profileUsage)
			}
			pos = append(pos, arg)
		}
	}
	if len(pos) > 0 && slices.Contains([]string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}, strings.ToUpper(pos[0])) {
		method, pos = strings.ToUpper(pos[0]), pos[1:]
	}
	switch len(pos) {
	case 2:
		body = pos[1]
		fallthrough
	case 1:
		target = pos[0]
	default:
		return errors.New(profileUsage)
	}
	host := a.Config.Host
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		host, target = u.Scheme+"://"+u.Host, u.RequestURI()
	}
	if !strings.HasPrefix(target, "/") {
		return fmt.Errorf("profile: %q is not a path\n%s", target, profileUsage)
	}
	base, err := url.Parse(host)
	if err != nil {
		return err
	}
	run := func() (*devRecord, error) {
		rec := &devRecord{}
		r := httptest.NewRequestWithContext(context.WithValue(ctx, profileKey{}, rec), method, target, strings.NewReader(body))
		r.Host, r.RemoteAddr = base.Host, "127.0.0.1:1"
		r.Header.Set("Accept", "text/html, application/json")
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if as != "" {
			r.Header.Set("Authorization", "Bearer "+as)
		}
		a.Handler().ServeHTTP(httptest.NewRecorder(), r)
		if rec.ID == "" {
			return nil, fmt.Errorf("profile: %s %s was not profiled (a dev or health path?)", method, target)
		}
		return rec, nil
	}
	report := devReport{}
	if method == http.MethodGet || method == http.MethodHead {
		cold, err := run()
		if err != nil {
			return err
		}
		report.Cold = summarize(cold)
	} else {
		report.Note = "one run: a " + method + " writes, so it is not repeated for a warm cache"
	}
	if report.devRecord, err = run(); err != nil {
		return err
	}
	if explain {
		for i := range report.Groups {
			report.Groups[i].Explain = a.explain(ctx, report.Groups[i].Example)
		}
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	_, err = io.WriteString(out, report.text(false))
	return err
}

func profileCommand() Command {
	return Command{Name: "profile", Summary: "profiles a request in development: the SQL by shape, cache hits and misses, views (--explain adds EXPLAIN ANALYZE)",
		Run: func(ctx context.Context, app *App, args []string) error { return runProfile(ctx, app, args, os.Stdout) }}
}
