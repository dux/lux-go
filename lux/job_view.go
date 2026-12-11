package lux

// The job viewer at jobs.path, after LuxJob's dashboard: every job with its schedule, status,
// last and next run and response, a job's page with Add to queue, and the tail of the job log.
// Server-rendered HTML without scripts, for the users in admin_emails only.

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:embed job_view.html
var jobViewHTML string

var jobViewTemplate = template.Must(template.New("jobs").Funcs(template.FuncMap{
	"ago":  ago,
	"when": func(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") },
	"dur":  roundDuration,
}).Parse(jobViewHTML))

// registerJobViewer mounts the viewer's routes; Handler calls it when the app has jobs.
func (a *App) registerJobViewer() {
	p := a.Config.Jobs.Path
	a.mux.Handle("GET "+p, a.wrap(a.jobPage(a.serveJobs)))
	a.mux.Handle("GET "+p+"/{name}", a.wrap(a.jobPage(a.serveJob)))
	a.mux.Handle("POST "+p+"/{name}/add", a.wrap(a.jobPage(a.serveJobAdd)))
}

// jobPage lets only admins through: a guest is sent to sign in (auth.path), anyone else is
// refused. With jobs.subdomain the viewer exists only on that subdomain.
func (a *App) jobPage(h HandlerFunc) HandlerFunc {
	return func(c *Ctx) error {
		if sub := a.Config.Jobs.Subdomain; sub != "" && !strings.EqualFold(c.Subdomain(), sub) {
			return NotFound("no page at " + c.R.URL.Path)
		}
		if c.UserRef() == "" {
			if a.Config.Auth.Path != "" && c.R.Method == http.MethodGet {
				return c.Redirect(a.Config.Auth.Path + "?redirect_to=" + url.QueryEscape(c.R.URL.RequestURI()))
			}
			return Unauthorized("sign in first")
		}
		if !c.Admin() {
			return Forbidden("the job viewer is for admin_emails only")
		}
		return h(c)
	}
}

// jobRow is a registered job with its row in lux_jobs.
type jobRow struct {
	*job
	Rec     *jobRecord // the running row, else the last one updated; nil when the job has none
	Waiting int        // rows scheduled or failed, to run again
}

// ScheduleText is "every 1h", "cron 0 4 * * *" or "on demand".
func (r jobRow) ScheduleText() string {
	switch {
	case r.Cron != "":
		return "cron " + r.Cron
	case r.Every > 0:
		return "every " + roundDuration(r.Every)
	}
	return "on demand"
}

// StatusSID is the row's status_sid, "" without a row.
func (r jobRow) StatusSID() string {
	if r.Rec == nil {
		return ""
	}
	return r.Rec.Status
}

// StatusText is the status for people: Scheduled, Running, Failed, Done, Permanently failed.
func (r jobRow) StatusText() string {
	if r.Rec == nil {
		return "-"
	}
	return jobStatusNames[r.Rec.Status]
}

// Last is when the job last started or ended; zero when it has not run.
func (r jobRow) Last() time.Time {
	if r.Rec == nil || r.Rec.Status == jobScheduled {
		return time.Time{}
	}
	return r.Rec.UpdatedAt
}

// LastText is Last for people, "-" when the row does not say (a done one-off job's row is gone;
// the job log has its runs).
func (r jobRow) LastText() string {
	if t := r.Last(); !t.IsZero() {
		return ago(t)
	}
	return "-"
}

// Next is when the job runs next; zero when it runs no more or runs now.
func (r jobRow) Next() time.Time {
	if r.Rec == nil || r.Rec.Status == jobDead || r.Rec.Status == jobRunning {
		return time.Time{}
	}
	return r.Rec.RunAt
}

// NextText is Next for people: due now, in 5m, -, with the rows waiting beside it.
func (r jobRow) NextText() string {
	var s string
	switch next := r.Next(); {
	case next.IsZero():
		s = "-"
	case !next.After(time.Now()):
		s = "due now"
	default:
		s = ago(next)
	}
	if r.Waiting > 1 {
		s += " (" + strconv.Itoa(r.Waiting) + " waiting)"
	}
	return s
}

// Response is the row's last response, "" without a row.
func (r jobRow) Response() string {
	if r.Rec == nil {
		return ""
	}
	return r.Rec.Response
}

// Example is the job's opts with zero values as JSON, "" when it takes none.
func (r jobRow) Example() string { return r.example }

// jobRows is every registered job in registration order with its row.
func (a *App) jobRows(ctx context.Context) ([]jobRow, error) {
	recs, err := a.queryJobs(ctx, `SELECT DISTINCT ON (name) `+jobColumns+` FROM lux_jobs WHERE name = ANY($1)
		ORDER BY name, status_sid = $2 DESC, updated_at DESC`, a.jobOrder, jobRunning)
	if err != nil {
		return nil, err
	}
	byName := map[string]*jobRecord{}
	for _, rec := range recs {
		byName[rec.Name] = rec
	}
	waiting := map[string]int{}
	rows, err := a.pool.Query(ctx, `SELECT name, count(*) FROM lux_jobs WHERE name = ANY($1) AND status_sid IN ($2, $3) GROUP BY name`,
		a.jobOrder, jobScheduled, jobFailed)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			rows.Close()
			return nil, err
		}
		waiting[name] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]jobRow, 0, len(a.jobOrder))
	for _, name := range a.jobOrder {
		out = append(out, jobRow{job: a.jobs[name], Rec: byName[name], Waiting: waiting[name]})
	}
	return out, nil
}

// jobView is the data of every viewer page; View picks the page.
type jobView struct {
	View    string // overview or job
	Title   string
	Host    string
	Base    string // jobs.path
	User    string
	CSRF    string
	Nonce   string
	Refresh bool // a job runs: the page reloads itself
	Jobs    []jobRow
	Job     *jobRow
	Log     []jobLogLine
	LogFile string
}

func (a *App) renderJobs(c *Ctx, v jobView) error {
	v.Host = a.baseHost()
	v.Base = a.Config.Jobs.Path
	v.User = a.users.email(c.currentUser())
	v.CSRF = c.CSRF()
	v.Nonce = c.CSPNonce()
	v.LogFile = a.Config.Jobs.Log
	var buf bytes.Buffer
	if err := jobViewTemplate.ExecuteTemplate(&buf, "layout", v); err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.W.Header().Set("Cache-Control", "no-store")
	_, err := c.W.Write(buf.Bytes())
	return err
}

func (a *App) serveJobs(c *Ctx) error {
	rows, err := a.jobRows(c.Context())
	if err != nil {
		return err
	}
	v := jobView{View: "overview", Title: "Jobs", Jobs: rows, Log: a.jobLogTail("", 100)}
	for _, r := range rows {
		v.Refresh = v.Refresh || r.StatusSID() == jobRunning
	}
	return a.renderJobs(c, v)
}

// viewerJob is the job the route names, or a 404.
func (a *App) viewerJob(c *Ctx) (*job, error) {
	j := a.jobs[c.Param("name")]
	if j == nil {
		return nil, NotFound("no job " + c.Param("name"))
	}
	return j, nil
}

func (a *App) serveJob(c *Ctx) error {
	j, err := a.viewerJob(c)
	if err != nil {
		return err
	}
	rows, err := a.jobRows(c.Context())
	if err != nil {
		return err
	}
	var row jobRow
	for _, r := range rows {
		if r.job == j {
			row = r
		}
	}
	v := jobView{View: "job", Title: j.Name, Job: &row, Log: a.jobLogTail(j.Name, 1000), Refresh: row.StatusSID() == jobRunning}
	return a.renderJobs(c, v)
}

// serveJobAdd adds the job with the opts of its form (LuxJob's trigger) and shows its page.
func (a *App) serveJobAdd(c *Ctx) error {
	j, err := a.viewerJob(c)
	if err != nil {
		return err
	}
	var opts any
	if o := strings.TrimSpace(c.R.FormValue("opts")); o != "" {
		opts = json.RawMessage(o)
	}
	if err := a.addJob(c.Context(), a.db, j.Name, opts); err != nil {
		return err
	}
	return c.Redirect(a.Config.Jobs.Path + "/" + j.Name)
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

// roundDuration is d for people: 340ms, 2.1s, 4m12s, 10m, 1h.
func roundDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return d.Round(time.Millisecond).String()
	case d < time.Minute:
		return d.Round(100 * time.Millisecond).String()
	}
	s := d.Round(time.Second).String()
	if trimmed, ok := strings.CutSuffix(s, "m0s"); ok {
		s = trimmed + "m"
		if trimmed, ok := strings.CutSuffix(s, "h0m"); ok {
			s = trimmed + "h"
		}
	}
	return s
}
