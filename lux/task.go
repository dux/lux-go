package lux

// Background tasks: Task registers one, Enqueue queues a run, lux_task_runs holds every run.
// task_run.go runs them, task_log.go keeps their output and task_view.go is the admin viewer.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"text/tabwriter"
	"time"

	"github.com/dux/lux-go/lux/schedule"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TaskSpec describes a background task (Task).
type TaskSpec struct {
	Name     string        // ^[a-z][a-z0-9_-]*$, once per app
	Summary  string        // one line for the viewer and bin/app tasks
	Schedule string        // "every 10m" or a five-field cron expression in local time; "" = on demand only
	Timeout  time.Duration // ends the run's ctx; 0 = 10 minutes
	Retries  int           // new attempts after a failed, timed out or interrupted run, 1m, 2m, 4m ... (at most 1h) apart
}

const defaultTaskTimeout = 10 * time.Minute

type task struct {
	TaskSpec
	schedule schedule.Schedule         // zero for an on-demand task
	example  string                    // the params with zero values as JSON, "" when they take none
	check    func(params []byte) error // decodes params as the task would
	run      func(c *Ctx, params []byte) error
}

var taskNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// Task registers a background task. run gets a system context whose ctx ends on the timeout,
// a cancel from the viewer and at shutdown, and the run's params decoded into P (unknown fields
// are an error); c.Logf and c.LogWriter write the run's output. Tasks with a Schedule start on
// their own in every serving process (bin/app serve), once per slot; any task runs from the
// viewer, from c.Enqueue and from bin/app task. Register them where the models are registered.
//
//	lux.Task(app, lux.TaskSpec{Name: "verify-domains", Schedule: "30 4 * * *"},
//		func(c *lux.Ctx, _ struct{}) error { return verifyDomains(c) })
func Task[P any](app *App, spec TaskSpec, run func(c *Ctx, p P) error) {
	app.mustNotStart()
	if !taskNamePattern.MatchString(spec.Name) {
		panic(fmt.Sprintf("lux: task name %q must match %s", spec.Name, taskNamePattern))
	}
	if app.tasks[spec.Name] != nil {
		panic(fmt.Sprintf("lux: task %s is registered twice", spec.Name))
	}
	if spec.Retries < 0 {
		panic(fmt.Sprintf("lux: task %s: Retries can't be negative", spec.Name))
	}
	t := &task{TaskSpec: spec}
	if spec.Schedule != "" {
		s, err := schedule.Parse(spec.Schedule)
		if err != nil {
			panic(fmt.Sprintf("lux: task %s: schedule: %v", spec.Name, err))
		}
		t.schedule = s
	}
	if t.Timeout <= 0 {
		t.Timeout = defaultTaskTimeout
	}
	decode := func(params []byte) (P, error) {
		var p P
		dec := json.NewDecoder(bytes.NewReader(params))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return p, Invalid(fmt.Sprintf("task %s: params: %v", spec.Name, err))
		}
		return p, nil
	}
	t.check = func(params []byte) error {
		_, err := decode(params)
		return err
	}
	t.run = func(c *Ctx, params []byte) error {
		p, err := decode(params)
		if err != nil {
			return err
		}
		return run(c, p)
	}
	if typ := reflect.TypeFor[P](); typ.Kind() != reflect.Struct || typ.NumField() > 0 {
		b, _ := json.MarshalIndent(new(P), "", "  ")
		t.example = string(b)
	}
	if app.tasks == nil {
		app.tasks = map[string]*task{}
	}
	app.tasks[spec.Name] = t
	app.taskOrder = append(app.taskOrder, spec.Name)
}

// Enqueue queues a run of the task name with params (JSON encoded; nil for none) and returns its
// ref; a serving process starts it as soon as a worker is free. It writes through c.DB(), so
// inside lux.Tx the run is queued only when the transaction commits. The params are checked
// against the task's, so a mistake fails here, not in the run.
func (c *Ctx) Enqueue(name string, params any) (string, error) {
	t, raw, err := c.App.taskParams(name, params)
	if err != nil {
		return "", err
	}
	ref := newRef()
	db, ctx := c.DB(), c.Context()
	_, err = db.ExecContext(ctx, `INSERT INTO lux_task_runs (ref, task, trigger, status, params, due_at, creator_ref)
		VALUES (?, ?, ?, ?, ?::jsonb, ?, ?)`, ref, t.Name, triggerEnqueue, runQueued, string(raw), now(), c.UserRef())
	if err != nil {
		return "", err
	}
	// NOTIFY is transactional: inside lux.Tx it goes out on commit
	if _, err := db.ExecContext(ctx, "SELECT pg_notify(?, ?)", taskNotify, notifyWake); err != nil {
		return "", err
	}
	return ref, nil
}

// taskParams is the task name and params as the JSON a run stores, checked against the task's.
func (a *App) taskParams(name string, params any) (*task, []byte, error) {
	t := a.tasks[name]
	if t == nil {
		return nil, nil, fmt.Errorf("lux: no task %q", name)
	}
	var raw []byte
	switch p := params.(type) {
	case nil:
		raw = []byte("{}")
	case json.RawMessage:
		raw = p
	default:
		var err error
		if raw, err = json.Marshal(p); err != nil {
			return nil, nil, fmt.Errorf("lux: task %s: params: %w", name, err)
		}
	}
	if err := t.check(raw); err != nil {
		return nil, nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, nil, Invalid(fmt.Sprintf("task %s: params: %v", name, err))
	}
	return t, compact.Bytes(), nil
}

// migrateTasks creates lux_task_runs. Its partial unique indexes are what keep runs single
// across processes: one run per schedule slot, one running run per task.
func migrateTasks(ctx context.Context, pool *pgxpool.Pool) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS lux_task_runs (
			ref text PRIMARY KEY,
			task text NOT NULL,
			trigger text NOT NULL,
			status text NOT NULL,
			params jsonb NOT NULL DEFAULT '{}',
			attempt integer NOT NULL DEFAULT 1,
			due_at timestamptz NOT NULL,
			started_at timestamptz,
			ended_at timestamptz,
			beat_at timestamptz,
			host text NOT NULL DEFAULT '',
			creator_ref text NOT NULL DEFAULT '',
			error text NOT NULL DEFAULT '',
			output text NOT NULL DEFAULT '',
			created_at timestamptz NOT NULL DEFAULT now()
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS lux_task_runs_task_due_at_key ON lux_task_runs (task, due_at) WHERE trigger = 'schedule'`,
		`CREATE UNIQUE INDEX IF NOT EXISTS lux_task_runs_task_key ON lux_task_runs (task) WHERE status = 'running'`,
		`CREATE INDEX IF NOT EXISTS lux_task_runs_due_at_idx ON lux_task_runs (due_at) WHERE status = 'queued'`,
		`CREATE INDEX IF NOT EXISTS lux_task_runs_task_created_at_idx ON lux_task_runs (task, created_at DESC)`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func tasksCommand() Command {
	return Command{Name: "tasks", Summary: "lists the background tasks with their last and next run",
		Run: func(ctx context.Context, app *App, _ []string) error { return app.printTasks(ctx, os.Stdout) }}
}

func taskCommand() Command {
	return Command{Name: "task", Summary: "runs a task now, in the foreground: bin/app task <name> [json params]",
		Run: func(ctx context.Context, app *App, args []string) error {
			if len(args) == 0 || len(args) > 2 {
				return errors.New("usage: bin/app task <name> [json params]")
			}
			var params any
			if len(args) == 2 {
				params = json.RawMessage(args[1])
			}
			return app.runTaskNow(ctx, args[0], params, os.Stdout)
		}}
}

// printTasks is bin/app tasks: each task with its schedule, last run and next run.
func (a *App) printTasks(ctx context.Context, out io.Writer) error {
	rows, err := a.taskRows(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintln(out, "no tasks")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TASK\tSCHEDULE\tLAST RUN\tNEXT RUN")
	for _, r := range rows {
		last := "never"
		if r.Last != nil {
			last = fmt.Sprintf("%s %s (%s)", r.Last.Status, ago(r.Last.When()), r.Last.Took())
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Name, r.ScheduleText(), last, r.NextText())
	}
	return w.Flush()
}
