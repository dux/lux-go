package lux

// The task runner. Every serving process runs one: it queues the due schedule slots and claims
// queued runs from lux_task_runs, so a slot runs once whatever the number of processes, and the
// partial unique index on running runs keeps a task from running twice at a time. A running run
// writes its output and a heartbeat every few seconds; one whose heartbeat stopped (a crashed
// process) is marked interrupted by the next runner that looks.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dux/lux-go/lux/schedule"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	taskNotify       = "lux_tasks" // NOTIFY payload: notifyWake or "cancel:<ref>"
	notifyWake       = "wake"
	taskPoll         = 30 * time.Second // the longest a runner sleeps
	taskBeat         = 5 * time.Second  // a running run writes its output and beat_at this often
	taskStale        = time.Minute      // a running run without a heartbeat this long is interrupted
	taskPruneEvery   = time.Hour
	taskShutdownWait = 10 * time.Second
	maxTaskBackoff   = time.Hour
	maxCatchUp       = 100000 // cron slots stepped over to find the latest missed one
)

// Run statuses.
const (
	runQueued      = "queued"
	runRunning     = "running"
	runOK          = "ok"
	runFailed      = "failed"
	runTimeout     = "timeout"
	runInterrupted = "interrupted"
	runCanceled    = "canceled"
)

// Run triggers.
const (
	triggerSchedule = "schedule"
	triggerManual   = "manual" // the viewer's Run
	triggerEnqueue  = "enqueue"
	triggerRetry    = "retry"
	triggerCLI      = "cli" // bin/app task, App.RunTask
)

var (
	errTaskCanceled = errors.New("canceled from the task viewer")
	errTaskShutdown = errors.New("the server shut down")
)

// taskRun is a row of lux_task_runs.
type taskRun struct {
	Ref, Task, Trigger, Status string
	Params                     []byte
	Attempt                    int
	DueAt                      time.Time
	StartedAt, EndedAt, BeatAt *time.Time
	Host, CreatorRef, Error    string
	Output                     string // only read for one run
	CreatedAt                  time.Time
}

const runColumns = "ref, task, trigger, status, params, attempt, due_at, started_at, ended_at, beat_at, host, creator_ref, error, created_at"

func (r *taskRun) fields() []any {
	return []any{&r.Ref, &r.Task, &r.Trigger, &r.Status, &r.Params, &r.Attempt, &r.DueAt, &r.StartedAt, &r.EndedAt, &r.BeatAt, &r.Host, &r.CreatorRef, &r.Error, &r.CreatedAt}
}

// When is when the run started, or was queued when it has not.
func (r *taskRun) When() time.Time {
	if r.StartedAt != nil {
		return *r.StartedAt
	}
	return r.CreatedAt
}

// Took is how long the run ran (so far, while it runs), "-" before it started.
func (r *taskRun) Took() string {
	if r.StartedAt == nil {
		return "-"
	}
	end := time.Now()
	if r.EndedAt != nil {
		end = *r.EndedAt
	}
	return roundDuration(end.Sub(*r.StartedAt))
}

// Active is true for a queued or running run.
func (r *taskRun) Active() bool { return r.Status == runQueued || r.Status == runRunning }

type pgExec interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// queueRun inserts run as queued.
func queueRun(ctx context.Context, db pgExec, run *taskRun) error {
	_, err := db.Exec(ctx, `INSERT INTO lux_task_runs (ref, task, trigger, status, params, attempt, due_at, creator_ref)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, run.Ref, run.Task, run.Trigger, runQueued, run.Params, run.Attempt, run.DueAt, run.CreatorRef)
	return err
}

func (a *App) queryRuns(ctx context.Context, sql string, args ...any) ([]*taskRun, error) {
	rows, err := a.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	var out []*taskRun
	for rows.Next() {
		run := &taskRun{}
		if err := rows.Scan(run.fields()...); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

type taskRunner struct {
	app  *App
	host string // "<hostname> pid <pid>", on every run it starts
	now  func() time.Time
	boot time.Time // a cron task's first slot is the one after boot

	ctx    context.Context // the parent of every run; ends at shutdown
	stop   context.CancelCauseFunc
	wake   chan struct{}
	slots  chan struct{} // one per running run, tasks.workers of them
	wg     sync.WaitGroup
	done   chan struct{} // closed when the loop ends; nil when it never started
	pruned time.Time

	mu     sync.Mutex
	active map[string]*activeRun // by ref
}

type activeRun struct {
	run    *taskRun
	task   *task
	log    *runLog
	cancel context.CancelCauseFunc
	start  time.Time
	once   sync.Once // finish
}

// tasksRunner is the app's runner, made on first use: Run starts its loop, bin/app task and
// RunTask only run through it.
func (a *App) tasksRunner() *taskRunner {
	if r := a.runner.Load(); r != nil {
		return r
	}
	a.runnerMu.Lock()
	defer a.runnerMu.Unlock()
	if r := a.runner.Load(); r != nil {
		return r
	}
	host, _ := os.Hostname()
	ctx, stop := context.WithCancelCause(context.Background())
	r := &taskRunner{
		app:    a,
		host:   fmt.Sprintf("%s pid %d", host, os.Getpid()),
		now:    now,
		boot:   now(),
		ctx:    ctx,
		stop:   stop,
		wake:   make(chan struct{}, 1),
		slots:  make(chan struct{}, max(1, a.Config.Tasks.Workers)),
		active: map[string]*activeRun{},
	}
	a.runner.Store(r)
	return r
}

// startTasks starts the runner loop when the app has tasks; Run calls it.
func (a *App) startTasks() {
	if len(a.tasks) == 0 {
		return
	}
	if a.Config.Tasks.Path != "" && len(a.Config.AdminEmails) == 0 {
		slog.Warn("lux: no admin_emails, so nobody can open the task viewer", "path", a.Config.Tasks.Path)
	}
	a.tasksRunner().start()
}

// stopTasks stops the runner: no new runs, the running ones are canceled and get
// taskShutdownWait to return, then whatever still runs is recorded as interrupted.
func (a *App) stopTasks() {
	if r := a.runner.Load(); r != nil {
		r.shutdown()
	}
}

// taskNotified takes a lux_tasks notification from Listen.
func (a *App) taskNotified(payload string) {
	r := a.runner.Load()
	if r == nil {
		return
	}
	if ref, ok := strings.CutPrefix(payload, "cancel:"); ok {
		r.cancelRun(ref)
		return
	}
	r.poke()
}

func (r *taskRunner) start() {
	r.done = make(chan struct{})
	go func() {
		defer close(r.done)
		for {
			wait := r.tick(r.ctx)
			select {
			case <-r.ctx.Done():
				return
			case <-r.wake:
			case <-time.After(wait):
			}
		}
	}()
}

func (r *taskRunner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *taskRunner) shutdown() {
	r.stop(errTaskShutdown)
	if r.done != nil {
		<-r.done
	}
	finished := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(taskShutdownWait):
		r.mu.Lock()
		left := slices.Collect(maps.Values(r.active))
		r.mu.Unlock()
		for _, ar := range left {
			r.finish(ar, runInterrupted, errTaskShutdown)
		}
	}
}

func (r *taskRunner) cancelRun(ref string) {
	r.mu.Lock()
	ar := r.active[ref]
	r.mu.Unlock()
	if ar != nil {
		ar.cancel(errTaskCanceled)
	}
}

// tick does one round: prunes old runs (hourly), interrupts stale ones, queues the due schedule
// slots and starts queued runs while workers are free. It returns how long to sleep.
func (r *taskRunner) tick(ctx context.Context) time.Duration {
	now := r.now()
	logErr := func(what string, err error) {
		if err != nil && ctx.Err() == nil {
			slog.Error("lux: tasks: "+what, "err", err)
		}
	}
	if now.Sub(r.pruned) >= taskPruneEvery {
		r.pruned = now
		logErr("prune", r.prune(ctx, now))
	}
	logErr("reap", r.reap(ctx, now))
	next := now.Add(taskPoll)
	for _, name := range r.app.taskOrder {
		at, err := r.scheduleSlot(ctx, r.app.tasks[name], now)
		logErr("schedule "+name, err)
		if !at.IsZero() && at.Before(next) {
			next = at
		}
	}
	logErr("claim", r.claim(ctx, now))
	var due *time.Time
	err := r.app.pool.QueryRow(ctx, `SELECT min(q.due_at) FROM lux_task_runs q
		WHERE q.status = 'queued' AND q.task = ANY($1)
		AND NOT EXISTS (SELECT 1 FROM lux_task_runs b WHERE b.task = q.task AND b.status = 'running')`, r.app.taskOrder).Scan(&due)
	logErr("next run", err)
	if due != nil && due.Before(next) {
		next = *due
	}
	// a due run waiting for a worker starts when one finishes (poke); the floor keeps a stuck
	// claim from spinning
	return min(max(next.Sub(r.now()), time.Second), taskPoll)
}

// nextSlot is the schedule slot after the task's last one: right away for an "every" task that
// never ran, the first one after boot for a cron task.
func (r *taskRunner) nextSlot(t *task, last *time.Time) time.Time {
	switch {
	case t.schedule.IsZero():
		return time.Time{}
	case last != nil:
		return t.schedule.Next(last.In(time.Local))
	case t.schedule.Interval() > 0:
		return r.boot
	default:
		return t.schedule.Next(r.boot.In(time.Local))
	}
}

// latestSlot is the last slot from slot on that is not after now: missed slots run once.
func latestSlot(s schedule.Schedule, slot, now time.Time) time.Time {
	if iv := s.Interval(); iv > 0 {
		return slot.Add(now.Sub(slot) / iv * iv)
	}
	for range maxCatchUp {
		next := s.Next(slot)
		if next.IsZero() || next.After(now) {
			break
		}
		slot = next
	}
	return slot
}

// scheduleSlot queues the task's due slot, unless the task is queued or running (its missed slot
// then runs once it is done). It returns the next slot when none is due yet.
func (r *taskRunner) scheduleSlot(ctx context.Context, t *task, now time.Time) (time.Time, error) {
	if t.schedule.IsZero() {
		return time.Time{}, nil
	}
	const state = `SELECT max(due_at) FILTER (WHERE trigger = 'schedule'), count(*) FILTER (WHERE status IN ('queued', 'running')) > 0
		FROM lux_task_runs WHERE task = $1`
	var last *time.Time
	var busy bool
	if err := r.app.pool.QueryRow(ctx, state, t.Name).Scan(&last, &busy); err != nil {
		return time.Time{}, err
	}
	slot := r.nextSlot(t, last)
	if slot.After(now) || busy {
		return slot, nil
	}
	slot = latestSlot(t.schedule, slot, now).UTC()
	// processes queue a slot one at a time per task; the one that comes second sees the first's
	err := pgx.BeginFunc(ctx, r.app.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "lux_task_runs:"+t.Name); err != nil {
			return err
		}
		var last2 *time.Time
		if err := tx.QueryRow(ctx, state, t.Name).Scan(&last2, &busy); err != nil {
			return err
		}
		if busy || !sameTime(last, last2) {
			return nil
		}
		return queueRun(ctx, tx, &taskRun{Ref: newRef(), Task: t.Name, Trigger: triggerSchedule, Params: []byte("{}"), Attempt: 1, DueAt: slot})
	})
	return time.Time{}, err
}

func sameTime(a, b *time.Time) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Equal(*b))
}

// claim starts queued runs that are due while workers are free.
func (r *taskRunner) claim(ctx context.Context, now time.Time) error {
	for {
		select {
		case r.slots <- struct{}{}:
		default:
			return nil
		}
		run, err := r.claimOne(ctx, now)
		if run == nil {
			<-r.slots
			return err
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			defer func() {
				<-r.slots
				r.poke()
			}()
			_ = r.execute(r.ctx, run, nil)
		}()
	}
}

// claimOne marks the first due queued run of a task that is not running as running, nil when
// there is none (or another process started that task this moment).
func (r *taskRunner) claimOne(ctx context.Context, now time.Time) (*taskRun, error) {
	runs, err := r.app.queryRuns(ctx, `UPDATE lux_task_runs SET status = 'running', started_at = $1, beat_at = $1, host = $2
		WHERE ref = (
			SELECT q.ref FROM lux_task_runs q
			WHERE q.status = 'queued' AND q.due_at <= $1 AND q.task = ANY($3)
			AND NOT EXISTS (SELECT 1 FROM lux_task_runs b WHERE b.task = q.task AND b.status = 'running')
			ORDER BY q.due_at, q.created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+runColumns, now, r.host, r.app.taskOrder)
	if isUniqueViolation(err) {
		return nil, nil
	}
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return runs[0], nil
}

// execute runs a claimed run in this goroutine until the task returns, then records how it
// ended; its error is the task's, or why it did not finish.
func (r *taskRunner) execute(parent context.Context, run *taskRun, echo io.Writer) error {
	t := r.app.tasks[run.Task]
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	ctx, cancelTimeout := context.WithTimeout(ctx, t.Timeout)
	defer cancelTimeout()
	ar := &activeRun{run: run, task: t, log: r.app.openRunLog(run, echo), cancel: cancel, start: time.Now()}
	r.mu.Lock()
	r.active[run.Ref] = ar
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.active, run.Ref)
		r.mu.Unlock()
	}()

	c := AsSystem(r.app.NewCtx(ctx))
	c.run = ar.log
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- &panicError{value: p, frames: panicFrames()}
			}
		}()
		done <- t.run(c, run.Params)
	}()
	beat := time.NewTicker(taskBeat)
	defer beat.Stop()
	for {
		select {
		case err := <-done:
			status := runStatus(ctx, err)
			if status == runTimeout || status == runInterrupted || status == runCanceled {
				err = endedEarly(err, status, context.Cause(ctx), t.Timeout)
			}
			r.finish(ar, status, err)
			if status != runOK {
				return fmt.Errorf("task %s %s: %w", run.Task, status, err)
			}
			return nil
		case <-beat.C:
			r.heartbeat(ar)
		}
	}
}

// runStatus is how a run that returned err ended: a task that returns nil is ok however late.
func runStatus(ctx context.Context, err error) string {
	cause := context.Cause(ctx)
	switch {
	case err == nil:
		return runOK
	case errors.Is(cause, errTaskCanceled):
		return runCanceled
	case errors.Is(cause, context.DeadlineExceeded):
		return runTimeout
	case ctx.Err() != nil:
		return runInterrupted
	default:
		return runFailed
	}
}

// endedEarly is the error of a run whose ctx ended: why, then what the task returned unless that
// only repeats the ctx's error.
func endedEarly(err error, status string, cause error, timeout time.Duration) error {
	reason := cause.Error()
	if status == runTimeout {
		reason = "timed out after " + timeout.String()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return errors.New(reason)
	}
	return fmt.Errorf("%s: %w", reason, err)
}

// heartbeat writes the run's output (when it changed) and beat_at.
func (r *taskRunner) heartbeat(ar *activeRun) {
	ctx, cancel := context.WithTimeout(context.Background(), taskBeat)
	defer cancel()
	out, dirty := ar.log.snapshot()
	var err error
	if dirty {
		_, err = r.app.pool.Exec(ctx, "UPDATE lux_task_runs SET beat_at = $2, output = $3 WHERE ref = $1 AND status = 'running'", ar.run.Ref, r.now(), out)
	} else {
		_, err = r.app.pool.Exec(ctx, "UPDATE lux_task_runs SET beat_at = $2 WHERE ref = $1 AND status = 'running'", ar.run.Ref, r.now())
	}
	if err != nil {
		slog.Error("lux: tasks: heartbeat", "task", ar.run.Task, "ref", ar.run.Ref, "err", err)
	}
}

// finish records how the run ended, once, and queues its retry; a failed or timed out run also
// goes to the exceptions log.
func (r *taskRunner) finish(ar *activeRun, status string, err error) {
	ar.once.Do(func() {
		run := ar.run
		errText := ""
		if err != nil {
			errText = exceptionDump(err)
		}
		ar.log.end(status, time.Since(ar.start), errText)
		out, _ := ar.log.snapshot()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		n := r.now()
		dbErr := pgx.BeginFunc(ctx, r.app.pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE lux_task_runs SET status = $2, ended_at = $3, beat_at = $3, error = $4, output = $5
				WHERE ref = $1 AND status = 'running'`, run.Ref, status, n, errText, out)
			if err != nil || tag.RowsAffected() == 0 { // reaped meanwhile: the reaper queued the retry
				return err
			}
			return r.retry(ctx, tx, run, status, n)
		})
		if dbErr != nil {
			slog.Error("lux: tasks: finish", "task", run.Task, "ref", run.Ref, "err", dbErr)
		}
		// a *lux.Error (a 4xx: bad params, a row that is gone) is the task refusing, as in a request
		var refused *Error
		if (status == runFailed || status == runTimeout) && !errors.As(err, &refused) {
			ex := newExceptionAt("task "+run.Task, err)
			ex.rec.Tags = append(ex.rec.Tags, "task")
			r.app.logException(ex)
		}
		r.poke()
	})
}

// retry queues the next attempt of a run that did not succeed, while the task has retries left.
func (r *taskRunner) retry(ctx context.Context, db pgExec, run *taskRun, status string, now time.Time) error {
	t := r.app.tasks[run.Task]
	if t == nil || status == runOK || status == runCanceled || run.Attempt > t.Retries {
		return nil
	}
	backoff := min(time.Minute<<(run.Attempt-1), maxTaskBackoff)
	return queueRun(ctx, db, &taskRun{Ref: newRef(), Task: run.Task, Trigger: triggerRetry, Params: run.Params,
		Attempt: run.Attempt + 1, DueAt: now.Add(backoff), CreatorRef: run.CreatorRef})
}

// reap marks running runs whose heartbeat stopped as interrupted and queues their retries.
func (r *taskRunner) reap(ctx context.Context, now time.Time) error {
	return pgx.BeginFunc(ctx, r.app.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE lux_task_runs SET status = 'interrupted', ended_at = $1,
			error = 'no heartbeat from ' || host || ' since ' || to_char(beat_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS') || ' UTC'
			WHERE status = 'running' AND beat_at < $2 RETURNING `+runColumns, now, now.Add(-taskStale))
		if err != nil {
			return err
		}
		runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*taskRun, error) {
			run := &taskRun{}
			return run, row.Scan(run.fields()...)
		})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if err := r.retry(ctx, tx, run, runInterrupted, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// prune deletes runs that ended more than tasks.keep ago, but each registered task's latest, so
// the viewer still shows when a rare task last ran.
func (r *taskRunner) prune(ctx context.Context, now time.Time) error {
	_, err := r.app.pool.Exec(ctx, `DELETE FROM lux_task_runs d
		WHERE d.status NOT IN ('queued', 'running') AND d.ended_at < $1
		AND (d.task <> ALL($2) OR d.ref <> (
			SELECT l.ref FROM lux_task_runs l WHERE l.task = d.task AND l.status NOT IN ('queued', 'running')
			ORDER BY l.created_at DESC LIMIT 1))`, now.Add(-r.app.Config.Tasks.Keep), r.app.taskOrder)
	return err
}

// RunTask runs the task name now, in this goroutine, and returns its error: what bin/app task
// does, and how a test runs a task. The run is recorded with the trigger "cli"; it fails when
// the task is running already.
func (a *App) RunTask(ctx context.Context, name string, params any) error {
	return a.runTaskNow(ctx, name, params, nil)
}

func (a *App) runTaskNow(ctx context.Context, name string, params any, echo io.Writer) error {
	t, raw, err := a.taskParams(name, params)
	if err != nil {
		return err
	}
	r := a.tasksRunner()
	n := r.now()
	run := &taskRun{Ref: newRef(), Task: t.Name, Trigger: triggerCLI, Status: runRunning, Params: raw, Attempt: 1,
		DueAt: n, StartedAt: &n, BeatAt: &n, Host: r.host, CreatedAt: n}
	_, err = a.pool.Exec(ctx, `INSERT INTO lux_task_runs (ref, task, trigger, status, params, attempt, due_at, started_at, beat_at, host)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7, $7, $8)`, run.Ref, run.Task, run.Trigger, run.Status, run.Params, run.Attempt, n, run.Host)
	if isUniqueViolation(err) {
		return fmt.Errorf("task %s is running already", name)
	}
	if err != nil {
		return err
	}
	return r.execute(ctx, run, echo)
}
