package lux

// The task viewer at tasks.path: every task with its last and next run, a task's runs, a run's
// output, and Run and Cancel. Server-rendered HTML without scripts, for the users in
// admin_emails only.

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:embed task_view.html
var taskViewHTML string

var taskViewTemplate = template.Must(template.New("tasks").Funcs(template.FuncMap{
	"ago":   ago,
	"when":  func(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") },
	"short": func(s string, n int) string { line, _, _ := strings.Cut(s, "\n"); return truncate(line, n) },
	"add":   func(a, b int) int { return a + b },
	"dur":   roundDuration,
}).Parse(taskViewHTML))

// registerTaskViewer mounts the viewer's routes; Handler calls it when the app has tasks.
func (a *App) registerTaskViewer() {
	p := a.Config.Tasks.Path
	a.mux.Handle("GET "+p, a.wrap(a.taskPage(a.serveTasks)))
	a.mux.Handle("GET "+p+"/{name}", a.wrap(a.taskPage(a.serveTask)))
	a.mux.Handle("POST "+p+"/{name}/run", a.wrap(a.taskPage(a.serveTaskRun)))
	a.mux.Handle("GET "+p+"/run/{ref}", a.wrap(a.taskPage(a.serveRun)))
	a.mux.Handle("POST "+p+"/run/{ref}/cancel", a.wrap(a.taskPage(a.serveRunCancel)))
}

// taskPage lets only admins through: a guest is sent to sign in (auth.path), anyone else is
// refused. With tasks.subdomain the viewer exists only on that subdomain.
func (a *App) taskPage(h HandlerFunc) HandlerFunc {
	return func(c *Ctx) error {
		if sub := a.Config.Tasks.Subdomain; sub != "" && !strings.EqualFold(c.Subdomain(), sub) {
			return NotFound("no page at " + c.R.URL.Path)
		}
		if c.UserRef() == "" {
			if a.Config.Auth.Path != "" && c.R.Method == http.MethodGet {
				return c.Redirect(a.Config.Auth.Path + "?redirect_to=" + url.QueryEscape(c.R.URL.RequestURI()))
			}
			return Unauthorized("sign in first")
		}
		if !c.Admin() {
			return Forbidden("the task viewer is for admin_emails only")
		}
		return h(c)
	}
}

// taskRow is a task with the state of its runs.
type taskRow struct {
	*task
	Last   *taskRun  // the latest run that started, nil when it never ran
	Queued int       // runs waiting
	Next   time.Time // the next schedule slot; zero for an on-demand task
}

// ScheduleText is the schedule as written, or "on demand".
func (r taskRow) ScheduleText() string {
	if r.Schedule == "" {
		return "on demand"
	}
	return r.Schedule
}

// NextText is the next run for people: queued, due now, in 5m or - (on demand).
func (r taskRow) NextText() string {
	switch {
	case r.Queued > 0:
		return strconv.Itoa(r.Queued) + " queued"
	case r.Next.IsZero():
		return "-"
	case !r.Next.After(time.Now()):
		return "due now"
	}
	return ago(r.Next)
}

// Example is the task's params with zero values as JSON, "" when it takes none.
func (r taskRow) Example() string { return r.example }

// Busy is true while the task has a queued or running run.
func (r taskRow) Busy() bool { return r.Queued > 0 || r.Last != nil && r.Last.Active() }

// taskRows is every task in registration order with its latest run, queue and next slot.
func (a *App) taskRows(ctx context.Context) ([]taskRow, error) {
	names := a.taskOrder
	last, err := a.queryRuns(ctx, `SELECT DISTINCT ON (task) `+runColumns+` FROM lux_task_runs
		WHERE task = ANY($1) AND status <> 'queued' ORDER BY task, created_at DESC`, names)
	if err != nil {
		return nil, err
	}
	byTask := map[string]*taskRun{}
	for _, run := range last {
		byTask[run.Task] = run
	}
	type state struct {
		lastDue *time.Time
		queued  int
	}
	states := map[string]state{}
	rows, err := a.pool.Query(ctx, `SELECT task, max(due_at) FILTER (WHERE trigger = 'schedule'), count(*) FILTER (WHERE status = 'queued')
		FROM lux_task_runs WHERE task = ANY($1) GROUP BY task`, names)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name string
		var s state
		if err := rows.Scan(&name, &s.lastDue, &s.queued); err != nil {
			rows.Close()
			return nil, err
		}
		states[name] = s
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r := a.tasksRunner()
	out := make([]taskRow, 0, len(names))
	for _, name := range names {
		t, s := a.tasks[name], states[name]
		out = append(out, taskRow{task: t, Last: byTask[name], Queued: s.queued, Next: r.nextSlot(t, s.lastDue)})
	}
	return out, nil
}

// taskView is the data of every viewer page; View picks the page.
type taskView struct {
	View    string // overview, task or run
	Title   string
	Host    string
	Base    string // tasks.path
	User    string
	CSRF    string
	Nonce   string
	Refresh bool // a run is queued or running: the page reloads itself
	Tasks   []taskRow
	Task    *taskRow
	Runs    []*taskRun
	Run     *taskRun
	Page    int
	Creator string // the email of the user who queued the run
	More    bool
	LogFile string
}

func (a *App) renderTasks(c *Ctx, v taskView) error {
	v.Host = a.baseHost()
	v.Base = a.Config.Tasks.Path
	v.User = a.users.email(c.currentUser())
	v.CSRF = c.CSRF()
	v.Nonce = c.CSPNonce()
	var buf bytes.Buffer
	if err := taskViewTemplate.ExecuteTemplate(&buf, "layout", v); err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.W.Header().Set("Cache-Control", "no-store")
	_, err := c.W.Write(buf.Bytes())
	return err
}

func (a *App) serveTasks(c *Ctx) error {
	rows, err := a.taskRows(c.Context())
	if err != nil {
		return err
	}
	recent, err := a.queryRuns(c.Context(), `SELECT `+runColumns+` FROM lux_task_runs WHERE task = ANY($1) ORDER BY created_at DESC LIMIT 50`, a.taskOrder)
	if err != nil {
		return err
	}
	v := taskView{View: "overview", Title: "Tasks", Tasks: rows, Runs: recent}
	for _, r := range rows {
		v.Refresh = v.Refresh || r.Busy()
	}
	return a.renderTasks(c, v)
}

// viewerTask is the task the route names, or a 404.
func (a *App) viewerTask(c *Ctx) (*task, error) {
	t := a.tasks[c.Param("name")]
	if t == nil {
		return nil, NotFound("no task " + c.Param("name"))
	}
	return t, nil
}

func (a *App) serveTask(c *Ctx) error {
	t, err := a.viewerTask(c)
	if err != nil {
		return err
	}
	rows, err := a.taskRows(c.Context())
	if err != nil {
		return err
	}
	var row taskRow
	for _, r := range rows {
		if r.task == t {
			row = r
		}
	}
	page := max(1, atoiOr(c.R.URL.Query().Get("page"), 1))
	runs, err := a.queryRuns(c.Context(), `SELECT `+runColumns+` FROM lux_task_runs WHERE task = $1 ORDER BY created_at DESC LIMIT $2 OFFSET $3`,
		t.Name, TablePageSize+1, (page-1)*TablePageSize)
	if err != nil {
		return err
	}
	more := len(runs) > TablePageSize
	if more {
		runs = runs[:TablePageSize]
	}
	v := taskView{View: "task", Title: t.Name, Task: &row, Runs: runs, Page: page, More: more, Refresh: row.Busy()}
	if dir := a.Config.Tasks.LogDir; dir != "" {
		v.LogFile = strings.TrimSuffix(dir, "/") + "/" + t.Name + ".log"
	}
	return a.renderTasks(c, v)
}

func atoiOr(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

// serveTaskRun queues a run from the viewer's Run button, with the params of its form, and
// shows it.
func (a *App) serveTaskRun(c *Ctx) error {
	t, err := a.viewerTask(c)
	if err != nil {
		return err
	}
	var params any
	if p := strings.TrimSpace(c.R.FormValue("params")); p != "" {
		params = json.RawMessage(p)
	}
	_, raw, err := a.taskParams(t.Name, params)
	if err != nil {
		return err
	}
	run := &taskRun{Ref: newRef(), Task: t.Name, Trigger: triggerManual, Params: raw, Attempt: 1, DueAt: now(), CreatorRef: c.UserRef()}
	if err := queueRun(c.Context(), a.pool, run); err != nil {
		return err
	}
	if _, err := a.pool.Exec(c.Context(), "SELECT pg_notify($1, $2)", taskNotify, notifyWake); err != nil {
		return err
	}
	return c.Redirect(a.Config.Tasks.Path + "/run/" + run.Ref)
}

// viewerRun is the run the route names, with its output, or a 404.
func (a *App) viewerRun(c *Ctx) (*taskRun, error) {
	run := &taskRun{}
	err := a.pool.QueryRow(c.Context(), `SELECT `+runColumns+`, output FROM lux_task_runs WHERE ref = $1`, c.Param("ref")).
		Scan(append(run.fields(), &run.Output)...)
	if IsNoRows(err) {
		return nil, NotFound("no run " + c.Param("ref"))
	}
	return run, err
}

func (a *App) serveRun(c *Ctx) error {
	run, err := a.viewerRun(c)
	if err != nil {
		return err
	}
	v := taskView{View: "run", Title: fmt.Sprintf("%s run %s", run.Task, run.Ref), Run: run, Refresh: run.Active(), Creator: run.CreatorRef}
	if run.CreatorRef != "" {
		if u, err := a.cachedRow(c.Context(), a.users.s, run.CreatorRef); err == nil && u != nil {
			v.Creator = a.users.email(u)
		}
	}
	return a.renderTasks(c, v)
}

// serveRunCancel cancels a queued run in place; a running one is told to stop through
// lux_tasks, in whichever process runs it.
func (a *App) serveRunCancel(c *Ctx) error {
	run, err := a.viewerRun(c)
	if err != nil {
		return err
	}
	switch run.Status {
	case runQueued:
		_, err = a.pool.Exec(c.Context(), `UPDATE lux_task_runs SET status = 'canceled', ended_at = $2, error = $3
			WHERE ref = $1 AND status = 'queued'`, run.Ref, now(), errTaskCanceled.Error())
	case runRunning:
		if r := a.runner.Load(); r != nil {
			r.cancelRun(run.Ref)
		}
		_, err = a.pool.Exec(c.Context(), "SELECT pg_notify($1, $2)", taskNotify, "cancel:"+run.Ref)
	}
	if err != nil {
		return err
	}
	return c.Redirect(a.Config.Tasks.Path + "/run/" + run.Ref)
}

// ago is t relative to now for people: 5s ago, in 3m, 2d ago; "-" for the zero time.
func ago(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	future := d < 0
	if future {
		d = -d
	}
	var s string
	switch {
	case d < time.Minute:
		s = strconv.Itoa(int(d.Seconds())) + "s"
	case d < time.Hour:
		s = strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		s = strconv.Itoa(int(d.Hours())) + "h"
	default:
		s = strconv.Itoa(int(d.Hours()/24)) + "d"
	}
	if future {
		return "in " + s
	}
	return s + " ago"
}
