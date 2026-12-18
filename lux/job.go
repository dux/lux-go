package lux

// Background jobs, after lux-fw's LuxJob: Job registers one, c.AddJob queues it and lux_jobs
// holds one row per job. A recurring job (Every or Cron) keeps its row and only moves its run_at;
// a one-off job's row is deleted once it is done. job_run.go runs them, job_log.go writes their
// log and job_view.go is the admin viewer.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron/v3"
	"github.com/uptrace/bun"
)

// JobOpts are a job's options (Job).
type JobOpts struct {
	Every   time.Duration // runs again this long after each start; 0 = on demand only
	Cron    string        // "0 4 * * *": runs at each match, UTC unless "CRON_TZ=Europe/Zagreb ..."; excludes Every
	Queue   string        // a jobs.queues name; "" = "default"
	Timeout time.Duration // ends the run's ctx; 0 = 60 seconds
	Retries int           // attempts before a failing job is marked permanently failed; 0 = 7
}

const (
	defaultJobTimeout = time.Minute
	defaultJobRetries = 7
	jobRetryBase      = time.Minute // the wait after the first failed attempt, 60% longer after each next one
	jobLater          = time.Hour   // when a one-off job runs again after it failed with JobError
	maxJobResponse    = 255
	jobNotify         = "lux_jobs" // NOTIFY channel: a job was added
	defaultJobQueue   = "default"
	maxJobLogOpts     = 200 // the opts a job log line shows, in characters
)

// Job statuses, lux_jobs.status_sid.
const (
	jobScheduled = "s"
	jobRunning   = "r"
	jobFailed    = "f"
	jobDone      = "d"
	jobDead      = "x" // failed Retries times: runs again only when added
)

var jobStatusNames = map[string]string{
	jobScheduled: "Scheduled",
	jobRunning:   "Running",
	jobFailed:    "Failed",
	jobDone:      "Done",
	jobDead:      "Permanently failed",
}

type job struct {
	JobOpts
	Name     string
	schedule cron.Schedule           // parsed Cron; nil without one
	example  string                  // the opts with zero values as JSON, "" when it takes none
	check    func(opts []byte) error // decodes opts as the job would
	run      func(c *Ctx, opts []byte) (string, error)
}

// recurring is true for a job with Every or Cron: it keeps one row.
func (j *job) recurring() bool { return j.Every > 0 || j.schedule != nil }

// firstRun is when a recurring job's new row is due: at once with Every, at the next match with
// Cron.
func (j *job) firstRun(now time.Time) time.Time {
	if j.schedule != nil {
		return j.schedule.Next(now)
	}
	return now
}

// nextRun is when the row runs again after a run that started at start: Every later, the next
// Cron match, or jobLater for a one-off job (which, once it succeeds, is deleted).
func (j *job) nextRun(start time.Time) time.Time {
	switch {
	case j.schedule != nil:
		return j.schedule.Next(start)
	case j.Every > 0:
		return start.Add(j.Every)
	}
	return start.Add(jobLater)
}

var jobNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// jobPrefix starts the names of lux's own jobs (lux_mail), which apps can't register.
const jobPrefix = "lux_"

// Job registers a background job (LuxJob.define). run gets a system context whose ctx ends on
// the timeout and the job's opts decoded into P (unknown fields are an error); what it returns
// is the job's response (the first 255 characters are kept) and c.Logf writes to the job log.
// An error fails the run: JobError or another 4xx *Error is an expected failure, anything else
// is retried with a growing wait and goes to exceptions_log. It runs in its Queue, which
// jobs.queues must name. Register jobs where the models are registered.
//
//	lux.Job(app, "cleanup", lux.JobOpts{Every: time.Hour},
//		func(c *lux.Ctx, _ struct{}) (string, error) { return cleanup(c) })
func Job[P any](app *App, name string, opts JobOpts, run func(c *Ctx, p P) (string, error)) {
	if strings.HasPrefix(name, jobPrefix) {
		panic(fmt.Sprintf("lux: job name %q: the prefix %s is lux's own", name, jobPrefix))
	}
	if opts.Queue == "" {
		opts.Queue = defaultJobQueue
	}
	if _, ok := app.Config.Jobs.Queues[opts.Queue]; !ok {
		panic(fmt.Sprintf("lux: job %s: no queue %q in jobs.queues", name, opts.Queue))
	}
	registerJob(app, name, opts, run)
}

// registerJob is Job without the checks that only apply to an app's jobs, for lux's own.
func registerJob[P any](app *App, name string, opts JobOpts, run func(c *Ctx, p P) (string, error)) {
	app.mustNotStart()
	if !jobNamePattern.MatchString(name) {
		panic(fmt.Sprintf("lux: job name %q must match %s", name, jobNamePattern))
	}
	if app.jobs[name] != nil {
		panic(fmt.Sprintf("lux: job %s is registered twice", name))
	}
	if opts.Every < 0 || opts.Timeout < 0 || opts.Retries < 0 {
		panic(fmt.Sprintf("lux: job %s: Every, Timeout and Retries can't be negative", name))
	}
	if opts.Timeout == 0 {
		opts.Timeout = defaultJobTimeout
	}
	if opts.Retries == 0 {
		opts.Retries = defaultJobRetries
	}
	if opts.Queue == "" {
		opts.Queue = defaultJobQueue
	}
	j := &job{JobOpts: opts, Name: name}
	if opts.Cron != "" {
		if opts.Every > 0 {
			panic(fmt.Sprintf("lux: job %s: Every and Cron exclude each other", name))
		}
		s, err := cron.ParseStandard(opts.Cron)
		if err != nil {
			panic(fmt.Sprintf("lux: job %s: Cron %q: %v", name, opts.Cron, err))
		}
		j.schedule = s
	}
	decode := func(raw []byte) (P, error) {
		var p P
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return p, Invalid(fmt.Sprintf("job %s: opts: %v", name, err))
		}
		return p, nil
	}
	j.check = func(raw []byte) error {
		_, err := decode(raw)
		return err
	}
	j.run = func(c *Ctx, raw []byte) (string, error) {
		p, err := decode(raw)
		if err != nil {
			return "", err
		}
		return run(c, p)
	}
	if typ := reflect.TypeFor[P](); typ.Kind() != reflect.Struct || typ.NumField() > 0 {
		b, _ := json.MarshalIndent(new(P), "", "  ")
		j.example = string(b)
	}
	if app.jobs == nil {
		app.jobs = map[string]*job{}
	}
	app.jobs[name] = j
	app.jobOrder = append(app.jobOrder, name)
}

// JobError is an expected failure (LuxJob.error): the job is marked failed with msg, nothing
// goes to the exceptions log and there is no retry; it runs again at its next Every, a one-off
// job an hour later. Any other 4xx *Error a job returns (a NotFound from Find) counts the same.
func JobError(msg string) *Error {
	return &Error{Status: http.StatusUnprocessableEntity, Code: "job_error", Message: msg}
}

// AddJob queues the job name with opts (JSON encoded; nil for none), to run as soon as its queue
// is free (LuxJob.add); a recurring job's row is moved to now instead. It writes through c.DB(),
// so inside lux.Tx the job is added only when the transaction commits. The opts are checked
// against the job's, so a mistake fails here, not in the run.
func (c *Ctx) AddJob(name string, opts any) error {
	return c.App.addJob(c.Context(), c.DB(), name, opts)
}

func (a *App) addJob(ctx context.Context, db bun.IDB, name string, opts any) error {
	j, raw, err := a.jobOpts(name, opts)
	if err != nil {
		return err
	}
	n := a.Now()
	at := n.Add(-24 * time.Hour) // ahead of every job already due, as LuxJob does
	added := false
	if j.recurring() {
		res, err := db.ExecContext(ctx, `UPDATE lux_jobs SET opts = ?::jsonb, run_at = ?, status_sid = ?, updated_at = ?
			WHERE name = ?`, string(raw), at, jobScheduled, n, name)
		if err != nil {
			return err
		}
		moved, _ := res.RowsAffected()
		added = moved > 0
	}
	if !added {
		if _, err := db.ExecContext(ctx, `INSERT INTO lux_jobs (ref, name, opts, run_at, created_at, updated_at) VALUES (?, ?, ?::jsonb, ?, ?, ?)`,
			newRef(), name, string(raw), at, n, n); err != nil {
			return err
		}
	}
	// NOTIFY is transactional: inside lux.Tx it goes out on commit
	_, err = db.ExecContext(ctx, "SELECT pg_notify(?, '')", jobNotify)
	return err
}

// jobOpts is the job name and opts as the JSON a row stores, checked against the job's.
func (a *App) jobOpts(name string, opts any) (*job, []byte, error) {
	j := a.jobs[name]
	if j == nil {
		return nil, nil, fmt.Errorf("lux: no job %q", name)
	}
	var raw []byte
	switch o := opts.(type) {
	case nil:
		raw = []byte("{}")
	case json.RawMessage:
		raw = o
	default:
		var err error
		if raw, err = json.Marshal(o); err != nil {
			return nil, nil, fmt.Errorf("lux: job %s: opts: %w", name, err)
		}
	}
	if err := j.check(raw); err != nil {
		return nil, nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, nil, Invalid(fmt.Sprintf("job %s: opts: %v", name, err))
	}
	return j, compact.Bytes(), nil
}

// migrateJobs creates lux_jobs, LuxJob's table. An app ported from lux-fw finds LuxJob's own
// table there (varchar text, timestamps without time zone written as UTC) and gets it upgraded
// to this shape once: a parameter compared with a varchar column and used as text elsewhere in
// one query is refused (42P08). The response stays nullable, as lux-fw writes it (a blank value
// is NULL there), so a lux-fw rollback on the same database runs its db:am without a change.
func migrateJobs(ctx context.Context, pool *pgxpool.Pool) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS lux_jobs (
			ref text PRIMARY KEY,
			name text NOT NULL,
			opts jsonb NOT NULL DEFAULT '{}',
			retry_count integer NOT NULL DEFAULT 0,
			run_at timestamptz NOT NULL,
			status_sid text NOT NULL DEFAULT 's',
			response text,
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now()
		)`,
		`DO $$ BEGIN
			IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema()
				AND table_name = 'lux_jobs' AND column_name = 'run_at' AND data_type = 'timestamp without time zone') THEN
				ALTER TABLE lux_jobs
					ALTER COLUMN name TYPE text,
					ALTER COLUMN status_sid TYPE text,
					ALTER COLUMN status_sid SET DEFAULT 's',
					ALTER COLUMN response TYPE text,
					ALTER COLUMN run_at TYPE timestamptz USING run_at AT TIME ZONE 'UTC',
					ALTER COLUMN created_at TYPE timestamptz USING created_at AT TIME ZONE 'UTC',
					ALTER COLUMN created_at SET DEFAULT now(),
					ALTER COLUMN updated_at TYPE timestamptz USING updated_at AT TIME ZONE 'UTC',
					ALTER COLUMN updated_at SET DEFAULT now();
				DROP INDEX IF EXISTS lux_jobs_run_at_index;
			END IF;
		END $$`,
		// tables made before the response was nullable
		`DO $$ BEGIN
			IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema()
				AND table_name = 'lux_jobs' AND column_name = 'response' AND is_nullable = 'NO') THEN
				ALTER TABLE lux_jobs ALTER COLUMN response DROP NOT NULL, ALTER COLUMN response DROP DEFAULT;
			END IF;
		END $$`,
		`CREATE INDEX IF NOT EXISTS lux_jobs_run_at_idx ON lux_jobs (run_at)`,
		`CREATE INDEX IF NOT EXISTS lux_jobs_name_idx ON lux_jobs (name)`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func jobsCommand() Command {
	return Command{Name: "jobs", Summary: "lists the background jobs with their status, last and next run",
		Run: func(ctx context.Context, app *App, _ []string) error { return app.printJobs(ctx, os.Stdout) }}
}

func jobCommand() Command {
	return Command{Name: "job", Summary: "runs a job now, in the foreground: bin/app job <name> [json opts]",
		Run: func(ctx context.Context, app *App, args []string) error {
			if len(args) == 0 || len(args) > 2 {
				return errors.New("usage: bin/app job <name> [json opts]")
			}
			var opts any
			if len(args) == 2 {
				opts = json.RawMessage(args[1])
			}
			_, err := app.runJobNow(ctx, args[0], opts, os.Stdout)
			return err
		}}
}

// printJobs is bin/app jobs: each job with its schedule, status, last and next run.
func (a *App) printJobs(ctx context.Context, out io.Writer) error {
	rows, err := a.jobRows(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintln(out, "no jobs")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "JOB\tQUEUE\tSCHEDULE\tSTATUS\tLAST RUN\tNEXT RUN\tRESPONSE")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, r.Queue, r.ScheduleText(), r.StatusText(), r.LastText(), r.NextText(), truncate(r.Response(), 60))
	}
	return w.Flush()
}
