package lux

// The job runner (LuxJob.run). One runner works per database schema: the serving process that
// holds the Postgres advisory lock runs the due jobs, each queue (jobs.queues) as many at once as
// it allows, and the others stand by and take the lock over when that process goes (Postgres
// frees it with the connection). Listen hands it the lux_jobs notifications AddJob sends, so an
// added job starts at once.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"
)

const (
	jobRelockWait = 5 * time.Second   // between lock attempts of a standby process
	minJobWake    = time.Second       // the shortest a runner sleeps
	maxJobWake    = 300 * time.Second // the longest, in case a notification was missed
	jobWriteWait  = 10 * time.Second  // for the writes that record how a run ended
)

// jobLockSQL takes the runner lock: per schema, so apps (and tests) on one database don't share it.
const jobLockSQL = "SELECT pg_try_advisory_lock(hashtext('lux_jobs:' || current_schema()))"

// jobRecord is a row of lux_jobs.
type jobRecord struct {
	Ref, Name            string
	Opts                 []byte
	RetryCount           int
	RunAt                time.Time
	Status, Response     string
	CreatedAt, UpdatedAt time.Time
}

// jobColumns read a row; response is nullable in LuxJob's own table (see migrateJobs)
const jobColumns = "ref, name, opts, retry_count, run_at, status_sid, coalesce(response, ''), created_at, updated_at"

func (r *jobRecord) fields() []any {
	return []any{&r.Ref, &r.Name, &r.Opts, &r.RetryCount, &r.RunAt, &r.Status, &r.Response, &r.CreatedAt, &r.UpdatedAt}
}

func (a *App) queryJobs(ctx context.Context, sql string, args ...any) ([]*jobRecord, error) {
	rows, err := a.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*jobRecord
	for rows.Next() {
		r := &jobRecord{}
		if err := rows.Scan(r.fields()...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type jobRunner struct {
	app     *App
	stop    context.CancelFunc
	done    chan struct{}
	wake    chan struct{}
	slots   map[string]chan struct{} // per queue, one entry per running job
	running sync.WaitGroup
}

// startJobs starts the runner when the app has jobs; Run calls it.
func (a *App) startJobs() {
	if len(a.jobs) == 0 {
		return
	}
	if a.Config.Jobs.Path != "" && len(a.Config.AdminEmails) == 0 {
		slog.Warn("lux: no admin_emails, so nobody can open the job viewer", "path", a.Config.Jobs.Path)
	}
	ctx, stop := context.WithCancel(context.Background())
	r := &jobRunner{app: a, stop: stop, done: make(chan struct{}), wake: make(chan struct{}, 1), slots: map[string]chan struct{}{}}
	for _, j := range a.jobs {
		if r.slots[j.Queue] == nil {
			// lux_mail's queue may be missing from a hand-built config
			r.slots[j.Queue] = make(chan struct{}, max(1, a.Config.Jobs.Queues[j.Queue]))
		}
	}
	a.runner.Store(r)
	go func() {
		defer close(r.done)
		r.loop(ctx)
	}()
}

// stopJobs stops the runner after the jobs in flight, which run to their end or their timeout as
// LuxJob's do; a process killed before that leaves them running, and the next runner queues them
// again.
func (a *App) stopJobs() {
	if r := a.runner.Swap(nil); r != nil {
		r.stop()
		<-r.done
	}
}

// jobNotified takes a lux_jobs notification from Listen.
func (a *App) jobNotified() {
	if r := a.runner.Load(); r != nil {
		r.poke()
	}
}

// poke wakes the runner: a job was added or a queue slot came free.
func (r *jobRunner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *jobRunner) loop(ctx context.Context) {
	standby := false
	for ctx.Err() == nil {
		if err := r.hold(ctx, &standby); err != nil && ctx.Err() == nil {
			slog.Error("lux: jobs", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(jobRelockWait):
		}
	}
}

// hold takes the runner lock and runs the jobs until ctx ends or the lock's connection fails; it
// returns nil at once when another process holds the lock.
func (r *jobRunner) hold(ctx context.Context, standby *bool) error {
	conn, err := r.app.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	var got bool
	if err := conn.QueryRow(ctx, jobLockSQL).Scan(&got); err != nil || !got {
		conn.Release()
		if err == nil && !*standby {
			slog.Info("lux: jobs: another process runs them; standing by")
			*standby = true
		}
		return err
	}
	// the lock lives as long as this connection, so it never goes back to the pool
	defer func() { _ = conn.Hijack().Close(context.Background()) }()
	// runs first: no job of this runner is left running when the lock goes
	defer r.running.Wait()
	*standby = false
	slog.Info("lux: jobs: runner started", "jobs", strings.Join(r.app.jobOrder, ", "))
	if err := r.app.prepareJobs(ctx); err != nil {
		return err
	}
	for {
		r.dispatch(ctx)
		if ctx.Err() != nil {
			return nil
		}
		// a dead connection has lost the lock: take it again
		if _, err := conn.Exec(ctx, "SELECT 1"); err != nil {
			return err
		}
		wait, err := r.nextWake(ctx)
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-r.wake:
		case <-time.After(wait):
		}
	}
}

// prepareJobs runs when a runner takes the lock: a job still marked running was cut off by a kill
// or a deploy and is queued again, and every recurring job gets its row.
func (a *App) prepareJobs(ctx context.Context) error {
	tag, err := a.pool.Exec(ctx, "UPDATE lux_jobs SET status_sid = $1, run_at = $2 WHERE status_sid = $3", jobScheduled, a.Now(), jobRunning)
	if err != nil {
		return err
	}
	if n := tag.RowsAffected(); n > 0 {
		slog.Info("lux: jobs: queued interrupted jobs again", "count", n)
	}
	return a.recurringRows(ctx)
}

// recurringRows gives every recurring job without a row its row, due at its firstRun.
func (a *App) recurringRows(ctx context.Context) error {
	n := a.Now()
	for _, name := range a.jobOrder {
		j := a.jobs[name]
		if !j.recurring() {
			continue
		}
		if _, err := a.pool.Exec(ctx, `INSERT INTO lux_jobs (ref, name, run_at, created_at, updated_at)
			SELECT $1, $2, $3, $4, $4 WHERE NOT EXISTS (SELECT 1 FROM lux_jobs WHERE name = $2)`, newRef(), name, j.firstRun(n), n); err != nil {
			return err
		}
	}
	return nil
}

// dueJobs are the rows to run now, oldest run_at first.
func (a *App) dueJobs(ctx context.Context) ([]*jobRecord, error) {
	return a.queryJobs(ctx, `SELECT `+jobColumns+` FROM lux_jobs
		WHERE run_at <= $1 AND status_sid NOT IN ($2, $3) ORDER BY run_at, created_at`, a.Now(), jobRunning, jobDead)
}

// dispatch starts every due job its queue has room for, each in its own goroutine, oldest run_at
// first; a queue that is full keeps its rows for a later pass, in their order. Once ctx ends it
// starts no more.
func (r *jobRunner) dispatch(ctx context.Context) {
	a := r.app
	due, err := a.dueJobs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("lux: jobs: due", "err", err)
		}
		return
	}
	full := map[string]bool{}
	for _, rec := range due {
		if ctx.Err() != nil {
			return
		}
		j := a.jobs[rec.Name]
		if j == nil {
			a.dropUnknownJob(rec)
			continue
		}
		slots := r.slots[j.Queue]
		if full[j.Queue] {
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			full[j.Queue] = true
			continue
		}
		claimed, err := a.claimJob(j, rec)
		if !claimed {
			if err != nil {
				slog.Error("lux: jobs: start", "job", rec.Name, "err", err)
			}
			<-slots
			continue
		}
		r.running.Add(1)
		go func() {
			defer func() {
				<-slots
				r.running.Done()
				r.poke()
			}()
			a.workJob(j, rec)
		}()
	}
}

// nextWake is how long the runner sleeps: until the next job of a queue with room is due, within
// minJobWake and maxJobWake. A full queue wakes the runner when one of its jobs ends.
func (r *jobRunner) nextWake(ctx context.Context) (time.Duration, error) {
	var names []string
	for name, j := range r.app.jobs {
		if slots := r.slots[j.Queue]; len(slots) < cap(slots) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return maxJobWake, nil
	}
	var next *time.Time
	err := r.app.pool.QueryRow(ctx, "SELECT min(run_at) FROM lux_jobs WHERE status_sid NOT IN ($1, $2) AND name = ANY($3)",
		jobRunning, jobDead, names).Scan(&next)
	if err != nil || next == nil {
		return maxJobWake, err
	}
	return min(max(next.Sub(r.app.Now()), minJobWake), maxJobWake), nil
}

// WorkJobs runs every due job here and now, one after another, as the runner would (each row
// claimed, how it ended recorded on it), until none is due, so jobs those jobs add run too. It is
// for tests: with SetClock it runs recurring jobs as their time comes, and mail sent with c.Mail
// lands in SentMail. Recurring jobs get their rows first; the error is the database's, a job's
// failure is recorded on its row.
func (a *App) WorkJobs(ctx context.Context) error {
	if err := a.recurringRows(ctx); err != nil {
		return err
	}
	for {
		due, err := a.dueJobs(ctx)
		if err != nil || len(due) == 0 {
			return err
		}
		for _, rec := range due {
			j := a.jobs[rec.Name]
			if j == nil {
				a.dropUnknownJob(rec)
				continue
			}
			claimed, err := a.claimJob(j, rec)
			if err != nil {
				return err
			}
			if claimed {
				a.workJob(j, rec)
			}
		}
	}
}

// dropUnknownJob deletes a row whose job is no longer registered.
func (a *App) dropUnknownJob(rec *jobRecord) {
	ctx, cancel := context.WithTimeout(context.Background(), jobWriteWait)
	defer cancel()
	slog.Error("lux: jobs: no such job, its row is deleted", "job", rec.Name, "ref", rec.Ref)
	if _, err := a.pool.Exec(ctx, "DELETE FROM lux_jobs WHERE ref = $1", rec.Ref); err != nil {
		slog.Error("lux: jobs: delete", "job", rec.Name, "err", err)
	}
}

// claimJob marks a due row running and moves its run_at to the next run (nextRun), so a row is
// never picked twice; false when another runner took it first.
func (a *App) claimJob(j *job, rec *jobRecord) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), jobWriteWait)
	defer cancel()
	start := a.Now()
	tag, err := a.pool.Exec(ctx, "UPDATE lux_jobs SET status_sid = $2, run_at = $3, updated_at = $4 WHERE ref = $1 AND status_sid <> $2",
		rec.Ref, jobRunning, j.nextRun(start), start)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// workJob runs a claimed row and records how it ended.
func (a *App) workJob(j *job, rec *jobRecord) {
	response, runErr := a.execJob(context.Background(), j, rec.Opts, nil)
	if err := a.finishJob(j, rec, response, runErr); err != nil {
		slog.Error("lux: jobs: finish", "job", rec.Name, "ref", rec.Ref, "err", err)
	}
}

// execJob runs j in this goroutine with its timeout; a panic is its error.
func (a *App) execJob(parent context.Context, j *job, opts []byte, echo io.Writer) (response string, err error) {
	ctx, cancel := context.WithTimeout(parent, j.Timeout)
	defer cancel()
	c := AsSystem(a.NewCtx(ctx))
	c.job = &jobRun{name: j.Name, echo: echo}
	func() {
		defer func() {
			if p := recover(); p != nil {
				err = &panicError{value: p, frames: panicFrames()}
			}
		}()
		response, err = j.run(c, opts)
	}()
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		reason := "timed out after " + roundDuration(j.Timeout)
		if errors.Is(err, context.DeadlineExceeded) {
			return response, errors.New(reason)
		}
		return response, fmt.Errorf("%s: %w", reason, err)
	}
	return response, err
}

// expectedJobError is true for JobError and any other 4xx *Error: the job refused, nothing broke.
func expectedJobError(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status < 500
}

// finishJob records how a run ended (LuxJob.run_job): a one-off job that succeeded is deleted, an
// expected failure waits for its next run, any other failure goes to the exceptions log and is
// retried after jobRetryWait until it failed Retries times.
func (a *App) finishJob(j *job, rec *jobRecord, response string, runErr error) error {
	ctx, cancel := context.WithTimeout(context.Background(), jobWriteWait)
	defer cancel()
	n := a.Now()
	switch {
	case runErr == nil:
		response = cutRunes(response, maxJobResponse)
		line := response
		if line == "" {
			line = "done"
		}
		if string(rec.Opts) != "{}" {
			line += " - " + truncate(string(rec.Opts), maxJobLogOpts)
		}
		a.logJob(j.Name, line, nil)
		if !j.recurring() {
			_, err := a.pool.Exec(ctx, "DELETE FROM lux_jobs WHERE ref = $1", rec.Ref)
			return err
		}
		_, err := a.pool.Exec(ctx, "UPDATE lux_jobs SET status_sid = $2, response = $3, retry_count = 0, updated_at = $4 WHERE ref = $1",
			rec.Ref, jobDone, response, n)
		return err

	case expectedJobError(runErr):
		a.logJob(j.Name, "ERROR: "+runErr.Error(), nil)
		_, err := a.pool.Exec(ctx, "UPDATE lux_jobs SET status_sid = $2, response = $3, updated_at = $4 WHERE ref = $1",
			rec.Ref, jobFailed, cutRunes("ERROR: "+runErr.Error(), maxJobResponse), n)
		return err
	}

	ex := newExceptionAt("job "+j.Name, runErr)
	ex.rec.Tags = append(ex.rec.Tags, "job")
	a.logException(ex)
	msg, _, _ := strings.Cut("UNHANDLED: "+runErr.Error(), "\n")
	attempts := rec.RetryCount + 1
	if attempts >= j.Retries {
		noun := "attempts"
		if attempts == 1 {
			noun = "attempt"
		}
		a.logJob(j.Name, fmt.Sprintf("PERMANENTLY FAILED after %d %s: %s", attempts, noun, msg), nil)
		_, err := a.pool.Exec(ctx, "UPDATE lux_jobs SET status_sid = $2, response = $3, retry_count = $4, updated_at = $5 WHERE ref = $1",
			rec.Ref, jobDead, cutRunes(msg, maxJobResponse), attempts, n)
		return err
	}
	wait := jobRetryWait(attempts)
	a.logJob(j.Name, fmt.Sprintf("%s (attempt %d of %d, again in %s)", msg, attempts, j.Retries, roundDuration(wait)), nil)
	_, err := a.pool.Exec(ctx, "UPDATE lux_jobs SET status_sid = $2, response = $3, retry_count = $4, run_at = $5, updated_at = $6 WHERE ref = $1",
		rec.Ref, jobFailed, cutRunes(msg, maxJobResponse), attempts, n.Add(wait), n)
	return err
}

// jobRetryWait is the wait after the given number of failed attempts: 60s, then 60% longer each
// time (96s, 154s, ...), as LuxJob's.
func jobRetryWait(attempts int) time.Duration {
	return time.Duration(float64(jobRetryBase) * math.Pow(1.6, float64(attempts-1))).Round(time.Second)
}

// cutRunes is s cut to its first n runes.
func cutRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// RunJob runs the job name now, in this goroutine and outside the queue (no lux_jobs row is read
// or written), and returns its response: what bin/app job does, and how a test runs a job.
func (a *App) RunJob(ctx context.Context, name string, opts any) (string, error) {
	return a.runJobNow(ctx, name, opts, nil)
}

func (a *App) runJobNow(ctx context.Context, name string, opts any, echo io.Writer) (string, error) {
	j, raw, err := a.jobOpts(name, opts)
	if err != nil {
		return "", err
	}
	response, err := a.execJob(ctx, j, raw, echo)
	if err != nil {
		a.logJob(name, "ERROR: "+err.Error(), echo)
		return response, fmt.Errorf("job %s: %w", name, err)
	}
	line := response
	if line == "" {
		line = "done"
	}
	a.logJob(name, line, echo)
	return response, nil
}
