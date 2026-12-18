package lux

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dux/lux-go/lux/luxtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

// jobRecs is every lux_jobs row of the job name, oldest first.
func jobRecs(t *testing.T, app *App, name string) []*jobRecord {
	t.Helper()
	out, err := app.queryJobs(context.Background(), `SELECT `+jobColumns+` FROM lux_jobs WHERE name = $1 ORDER BY created_at`, name)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// workJobs runs the due jobs (WorkJobs).
func workJobs(t *testing.T, app *App) {
	t.Helper()
	if err := app.WorkJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// waitFor fails the test when ok is not true within 5 seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestJobAddRunsOnceAndDeletesOneOff(t *testing.T) {
	var seen atomic.Int32
	app := newApp(t, nil, func(app *App) {
		Job(app, "report", JobOpts{}, func(c *Ctx, p struct {
			N int `json:"n"`
		}) (string, error) {
			seen.Store(int32(p.N))
			return "sent", nil
		})
	})
	u := createUser(t, app, "ann@example.com", "Ann")
	c := as(app, u)
	errRollback := errors.New("rollback")
	err := Tx(c, func(c *Ctx) error {
		if err := c.AddJob("report", map[string]int{"n": 1}); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) || len(jobRecs(t, app, "report")) != 0 {
		t.Fatalf("a rolled back AddJob left a row (err %v)", err)
	}
	if err := Tx(c, func(c *Ctx) error { return c.AddJob("report", map[string]int{"n": 3}) }); err != nil {
		t.Fatal(err)
	}
	got := jobRecs(t, app, "report")
	if len(got) != 1 || got[0].Status != jobScheduled || string(got[0].Opts) != `{"n": 3}` || got[0].RunAt.After(app.Now()) {
		t.Fatalf("added row = %+v (opts %s), want one due scheduled row", got, got[0].Opts)
	}
	workJobs(t, app)
	if seen.Load() != 3 {
		t.Errorf("the job got n = %d, want 3", seen.Load())
	}
	if got := jobRecs(t, app, "report"); len(got) != 0 {
		t.Errorf("a done one-off job kept its row: %+v", got[0])
	}
	var e *Error
	if err := c.AddJob("report", map[string]int{"m": 1}); !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		t.Errorf("AddJob with an unknown opt = %v, want a 400", err)
	}
	if err := c.AddJob("nope", nil); err == nil {
		t.Error("AddJob of an unknown job succeeded")
	}
}

func TestJobRecurringKeepsOneRow(t *testing.T) {
	var count atomic.Int32
	app := newApp(t, nil, func(app *App) {
		Job(app, "sweep", JobOpts{Every: time.Hour}, func(c *Ctx, _ struct{}) (string, error) {
			count.Add(1)
			return "swept", nil
		})
	})
	ctx := context.Background()
	for range 2 { // a second runner start adds no second row
		if err := app.prepareJobs(ctx); err != nil {
			t.Fatal(err)
		}
	}
	start := app.Now()
	workJobs(t, app)
	got := jobRecs(t, app, "sweep")
	if count.Load() != 1 || len(got) != 1 || got[0].Status != jobDone || got[0].Response != "swept" {
		t.Fatalf("first run: %d runs, rows %+v", count.Load(), got)
	}
	if d := got[0].RunAt.Sub(start); d < time.Hour || d > time.Hour+5*time.Second {
		t.Errorf("next run in %s, want an hour", d)
	}
	workJobs(t, app)
	if count.Load() != 1 {
		t.Fatalf("the job ran again before its hour")
	}
	if err := system(app).AddJob("sweep", nil); err != nil {
		t.Fatal(err)
	}
	workJobs(t, app)
	if got := jobRecs(t, app, "sweep"); count.Load() != 2 || len(got) != 1 {
		t.Errorf("after AddJob: %d runs, %d rows, want 2 runs on one row", count.Load(), len(got))
	}
}

// An app ported from lux-fw keeps LuxJob's table and its rows: migrating upgrades it, and the
// runner then seeds and runs a recurring job on it.
func TestJobUpgradesLuxFwTable(t *testing.T) {
	var count atomic.Int32
	app := newApp(t, nil, func(app *App) {
		Job(app, "sweep", JobOpts{Every: time.Hour}, func(c *Ctx, _ struct{}) (string, error) {
			count.Add(1)
			return "swept", nil
		})
	})
	ctx := context.Background()
	for _, stmt := range []string{
		`DROP TABLE lux_jobs`,
		`CREATE TABLE lux_jobs (ref text PRIMARY KEY, name varchar NOT NULL, opts jsonb NOT NULL DEFAULT '{}',
			retry_count integer NOT NULL DEFAULT 0, run_at timestamp NOT NULL, status_sid varchar NOT NULL DEFAULT 's',
			response varchar, created_at timestamp NOT NULL, updated_at timestamp NOT NULL)`,
		`CREATE INDEX lux_jobs_run_at_index ON lux_jobs (run_at)`,
		`INSERT INTO lux_jobs (ref, name, run_at, status_sid, created_at, updated_at)
			VALUES ('old', 'gone', '2030-01-02 10:00', 's', '2030-01-01 10:00', '2030-01-01 10:00')`,
	} {
		if _, err := app.pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // the upgrade runs once
		if err := migrateJobs(ctx, app.pool); err != nil {
			t.Fatal(err)
		}
	}
	var runAtIndexes []string
	rows, err := app.pool.Query(ctx, `SELECT indexname FROM pg_indexes
		WHERE schemaname = current_schema() AND tablename = 'lux_jobs' AND indexdef LIKE '%(run_at)' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		runAtIndexes = append(runAtIndexes, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(runAtIndexes) != 1 || runAtIndexes[0] != "lux_jobs_run_at_index" {
		t.Errorf("run_at indexes = %v, want lux-fw's lux_jobs_run_at_index alone", runAtIndexes)
	}
	old := jobRecs(t, app, "gone")
	if len(old) != 1 || !old[0].RunAt.Equal(time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)) || old[0].Response != "" {
		t.Fatalf("upgraded row = %+v, want run_at 2030-01-02 10:00 UTC and an empty response", old)
	}
	if err := app.prepareJobs(ctx); err != nil {
		t.Fatal(err)
	}
	workJobs(t, app)
	if got := jobRecs(t, app, "sweep"); count.Load() != 1 || len(got) != 1 || got[0].Response != "swept" {
		t.Errorf("recurring job on the upgraded table: %d runs, rows %+v", count.Load(), got)
	}
}

func TestJobFailures(t *testing.T) {
	app := newApp(t, nil, func(app *App) {
		Job(app, "flaky", JobOpts{Retries: 2}, func(c *Ctx, _ struct{}) (string, error) {
			return "", errors.New("boom 42")
		})
		Job(app, "refuse", JobOpts{}, func(c *Ctx, _ struct{}) (string, error) {
			return "", JobError("nothing to do")
		})
		Job(app, "slow", JobOpts{Timeout: 20 * time.Millisecond}, func(c *Ctx, _ struct{}) (string, error) {
			<-c.Context().Done()
			return "", c.Context().Err()
		})
		Job(app, "crash", JobOpts{}, func(c *Ctx, _ struct{}) (string, error) {
			panic("kaboom")
		})
	})
	app.Config.ExceptionsLog = filepath.Join(t.TempDir(), "app.exceptions.log")
	ctx := context.Background()
	c := system(app)
	for _, name := range []string{"flaky", "refuse"} {
		if err := c.AddJob(name, nil); err != nil {
			t.Fatal(err)
		}
	}
	start := app.Now()
	workJobs(t, app)
	flaky := jobRecs(t, app, "flaky")[0]
	if flaky.Status != jobFailed || flaky.RetryCount != 1 || flaky.Response != "UNHANDLED: boom 42" ||
		flaky.RunAt.Before(start.Add(time.Minute)) || flaky.RunAt.After(start.Add(time.Minute+5*time.Second)) {
		t.Fatalf("after one failure: %+v", flaky)
	}
	refuse := jobRecs(t, app, "refuse")[0]
	if refuse.Status != jobFailed || refuse.RetryCount != 0 || refuse.Response != "ERROR: nothing to do" || refuse.RunAt.Before(start.Add(59*time.Minute)) {
		t.Fatalf("JobError: %+v, want failed, no retry count, again in an hour", refuse)
	}
	// the second attempt is the last
	if _, err := app.pool.Exec(ctx, "UPDATE lux_jobs SET run_at = now() - interval '1s' WHERE name = 'flaky'"); err != nil {
		t.Fatal(err)
	}
	workJobs(t, app)
	if flaky := jobRecs(t, app, "flaky")[0]; flaky.Status != jobDead || flaky.RetryCount != 2 {
		t.Fatalf("after the last attempt: %+v, want permanently failed", flaky)
	}
	logged, err := os.ReadFile(app.Config.ExceptionsLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"description":"job flaky"`) || !strings.Contains(lines[0], `"tags":["job"]`) {
		t.Errorf("exceptions log (flaky twice, JobError never) = %s", logged)
	}

	if _, err := app.RunJob(ctx, "slow", nil); err == nil || !strings.HasSuffix(err.Error(), "timed out after 20ms") {
		t.Errorf("timed out job = %v", err)
	}
	if _, err := app.RunJob(ctx, "crash", nil); err == nil || !strings.Contains(err.Error(), "panic: kaboom") {
		t.Errorf("panicking job = %v", err)
	}
	if retryWaits := []time.Duration{jobRetryWait(1), jobRetryWait(2), jobRetryWait(3)}; retryWaits[0] != time.Minute ||
		retryWaits[1] != 96*time.Second || retryWaits[2] != 154*time.Second {
		t.Errorf("retry waits = %v, want 1m, 1m36s, 2m34s", retryWaits)
	}
}

// twoApps are two apps on one schema, as two serving processes, each with the jobs register adds.
func twoApps(t *testing.T, register func(*App)) (*App, *App) {
	t.Helper()
	var pc *pgxpool.Config
	first := newApp(t, func(c *pgxpool.Config) { pc = c }, register)
	second := openApp(t, first.Config, pc)
	register(second)
	return first, second
}

func TestJobRunnerOnePerSchema(t *testing.T) {
	var count atomic.Int32
	release := make(chan struct{})
	a1, a2 := twoApps(t, func(app *App) {
		Job(app, "once", JobOpts{}, func(c *Ctx, _ struct{}) (string, error) {
			count.Add(1)
			<-release
			return "", nil
		})
	})
	ctx := context.Background()
	// a run cut off by a killed process: the runner that takes the lock queues it again
	if _, err := a1.pool.Exec(ctx, `INSERT INTO lux_jobs (ref, name, run_at, status_sid) VALUES ($1, 'once', $2, 'r')`,
		newRef(), a1.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	a1.startJobs()
	a2.startJobs()
	waitFor(t, "the interrupted job to run again", func() bool { return count.Load() == 1 })
	if err := system(a2).AddJob("once", nil); err != nil {
		t.Fatal(err)
	}
	a1.jobNotified()
	a2.jobNotified()
	time.Sleep(200 * time.Millisecond)
	if n := count.Load(); n != 1 {
		t.Fatalf("a second job started beside the running one (%d runs): two runners hold the lock", n)
	}
	close(release)
	waitFor(t, "the added job to run", func() bool { return count.Load() == 2 })
	waitFor(t, "both rows to be done", func() bool { return len(jobRecs(t, a1, "once")) == 0 })
	a1.stopJobs()
	a2.stopJobs()
}

func TestJobShutdownLetsTheRunningJobFinish(t *testing.T) {
	started := make(chan struct{})
	app := newApp(t, nil, func(app *App) {
		Job(app, "watch", JobOpts{Every: time.Hour}, func(c *Ctx, _ struct{}) (string, error) {
			close(started)
			time.Sleep(100 * time.Millisecond)
			return "finished", c.Context().Err()
		})
	})
	app.startJobs()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the runner did not start the due job")
	}
	app.stopJobs()
	if rec := jobRecs(t, app, "watch")[0]; rec.Status != jobDone || rec.Response != "finished" {
		t.Errorf("job stopped by shutdown: %s %q, want done", rec.Status, rec.Response)
	}
}

func TestJobLogAndCommands(t *testing.T) {
	app := newApp(t, nil, func(app *App) {
		Job(app, "echo", JobOpts{Every: 30 * time.Minute}, func(c *Ctx, _ struct{}) (string, error) {
			c.Logf("checked %d domains\nall fine", 3)
			return "ok 3", nil
		})
		Job(app, "adhoc", JobOpts{}, func(c *Ctx, _ struct{}) (string, error) { return "", nil })
	})
	app.Config.Jobs.Log = filepath.Join(t.TempDir(), "log", "lux_job.log")
	ctx := context.Background()
	var term bytes.Buffer
	if resp, err := app.runJobNow(ctx, "echo", nil, &term); err != nil || resp != "ok 3" {
		t.Fatalf("runJobNow = %q, %v", resp, err)
	}
	if got := jobRecs(t, app, "echo"); len(got) != 0 {
		t.Errorf("bin/app lux job wrote a row: %+v", got[0])
	}
	file, err := os.ReadFile(app.Config.Jobs.Log)
	if err != nil {
		t.Fatal(err)
	}
	stamp := `\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ `
	want := `^` + stamp + `\[echo\] checked 3 domains\n` + stamp + `\[echo\] all fine\n` + stamp + `\[echo\] ok 3\n$`
	if !regexp.MustCompile(want).Match(file) || term.String() != string(file) {
		t.Errorf("job log = %q, terminal = %q", file, term.String())
	}
	if tail := app.jobLogTail("echo", 2); len(tail) != 2 || tail[0].Text != "ok 3" || tail[1].Text != "all fine" || tail[0].At.IsZero() {
		t.Errorf("tail = %+v, want the last two lines newest first", tail)
	}

	if err := app.prepareJobs(ctx); err != nil {
		t.Fatal(err)
	}
	workJobs(t, app)
	var out bytes.Buffer
	if err := app.printJobs(ctx, &out); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^echo\s+default\s+every 30m\s+Done\s+\d+s ago\s+in (29|30)m\s+ok 3$`).MatchString(out.String()) ||
		!regexp.MustCompile(`(?m)^adhoc\s+default\s+on demand\s+-\s+-\s+-\s*$`).MatchString(out.String()) ||
		!regexp.MustCompile(`(?m)^lux_mail\s+mail\s+on demand\s`).MatchString(out.String()) {
		t.Errorf("bin/app lux jobs =\n%s", out.String())
	}
}

func TestJobViewer(t *testing.T) {
	app := newApp(t, nil, func(app *App) {
		Job(app, "echo", JobOpts{Every: time.Hour}, func(c *Ctx, _ struct{}) (string, error) { return "", nil })
		Job(app, "mail", JobOpts{}, func(c *Ctx, p struct {
			To string `json:"to"`
		}) (string, error) {
			return "", nil
		})
		app.Get(luxtest.CSRFPath, func(c *Ctx) error { return c.Text(200, c.CSRF()) })
	})
	app.Config.AdminEmails = []string{"Admin@Example.com"}
	createUser(t, app, "admin@example.com", "Admin")
	createUser(t, app, "bob@example.com", "Bob")
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	const base = "http://lvh.me:3000/lux/jobs"

	guest := luxtest.NewBrowser(t, srv)
	if res := guest.Get(base); res.Status != http.StatusFound || res.Location != "/authcog?redirect_to=%2Flux%2Fjobs" {
		t.Fatalf("guest: %d %q, want the sign-in redirect", res.Status, res.Location)
	}
	login := func(email string) *luxtest.Browser {
		b := luxtest.NewBrowser(t, srv)
		if res := b.Get(base + "?uref=" + email); res.Status != http.StatusFound {
			t.Fatalf("login %s: %d", email, res.Status)
		}
		return b
	}
	if res := login("bob@example.com").Get(base); res.Status != http.StatusForbidden {
		t.Fatalf("non-admin: %d, want 403", res.Status)
	}

	b := login("admin@example.com")
	res := b.Get(base)
	if res.Status != http.StatusOK || !strings.Contains(res.Body, "<b>echo</b>") || !strings.Contains(res.Body, "every 1h") || !strings.Contains(res.Body, "on demand") {
		t.Fatalf("overview: %d %s", res.Status, res.Body)
	}
	req, _ := http.NewRequest(http.MethodPost, base+"/mail/add", strings.NewReader("opts=%7B%7D"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res := b.Do(req); res.Status != http.StatusForbidden {
		t.Fatalf("Add without the CSRF token: %d, want 403", res.Status)
	}
	if res := b.Post(base+"/mail/add", url.Values{"opts": {`{"too": 1}`}}); res.Status != http.StatusBadRequest || len(jobRecs(t, app, "mail")) != 0 {
		t.Fatalf("Add with a bad opt: %d, want 400 and no row", res.Status)
	}
	res = b.Post(base+"/mail/add", url.Values{"opts": {`{"to": "ann@example.com"}`}})
	got := jobRecs(t, app, "mail")
	if res.Status != http.StatusFound || res.Location != "/lux/jobs/mail" || len(got) != 1 || string(got[0].Opts) != `{"to": "ann@example.com"}` {
		t.Fatalf("Add: %d %q, rows %+v", res.Status, res.Location, got)
	}
	res = b.Get("http://lvh.me:3000" + res.Location)
	if res.Status != http.StatusOK || !strings.Contains(res.Body, "Scheduled") || !strings.Contains(res.Body, "due now") || !strings.Contains(res.Body, `name="opts"`) {
		t.Errorf("job page: %d %s", res.Status, res.Body)
	}
	if res := b.Get(base + "/nope"); res.Status != http.StatusNotFound {
		t.Errorf("unknown job: %d, want 404", res.Status)
	}

	app.Config.Jobs.Subdomain = "jobs"
	if res := b.Get(base); res.Status != http.StatusNotFound {
		t.Errorf("with jobs.subdomain, the root host: %d, want 404", res.Status)
	}
	if res := guest.Get("http://jobs.lvh.me:3000/lux/jobs"); res.Status != http.StatusFound {
		t.Errorf("with jobs.subdomain, jobs.<host>: %d, want the sign-in redirect", res.Status)
	}
}

func TestJobRegistrationPanics(t *testing.T) {
	app := newApp(t, nil, nil)
	for name, reg := range map[string]func(){
		"bad name": func() {
			Job(app, "Bad-Name", JobOpts{}, func(c *Ctx, _ struct{}) (string, error) { return "", nil })
		},
		"negative": func() {
			Job(app, "y", JobOpts{Every: -time.Second}, func(c *Ctx, _ struct{}) (string, error) { return "", nil })
		},
		"lux prefix": func() {
			Job(app, "lux_x", JobOpts{}, func(c *Ctx, _ struct{}) (string, error) { return "", nil })
		},
		"unknown queue": func() {
			Job(app, "q", JobOpts{Queue: "nope"}, func(c *Ctx, _ struct{}) (string, error) { return "", nil })
		},
		"bad cron": func() {
			Job(app, "c", JobOpts{Cron: "61 * * * *"}, func(c *Ctx, _ struct{}) (string, error) { return "", nil })
		},
		"every and cron": func() {
			Job(app, "ec", JobOpts{Every: time.Hour, Cron: "0 4 * * *"}, func(c *Ctx, _ struct{}) (string, error) { return "", nil })
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			reg()
		}()
	}
}

// A queue runs as many jobs at once as jobs.queues allows, the next one waits for a free slot,
// and another queue is not held up by it.
func TestJobQueues(t *testing.T) {
	var running, peak, quick atomic.Int32
	release := make(chan struct{})
	app := newApp(t, nil, func(app *App) {
		app.Config.Jobs.Queues["wide"] = 2
		Job(app, "slow", JobOpts{Queue: "wide"}, func(c *Ctx, _ struct{}) (string, error) {
			n := running.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			<-release
			running.Add(-1)
			return "", nil
		})
		Job(app, "quick", JobOpts{}, func(c *Ctx, _ struct{}) (string, error) {
			quick.Add(1)
			return "", nil
		})
	})
	c := system(app)
	for range 3 {
		if err := c.AddJob("slow", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.AddJob("quick", nil); err != nil {
		t.Fatal(err)
	}
	app.startJobs()
	waitFor(t, "two slow jobs at once", func() bool { return running.Load() == 2 })
	waitFor(t, "the default queue's job beside them", func() bool { return quick.Load() == 1 })
	time.Sleep(200 * time.Millisecond)
	if n := running.Load(); n != 2 {
		t.Fatalf("%d slow jobs run at once, want the queue's 2", n)
	}
	close(release)
	waitFor(t, "the third slow job", func() bool { return len(jobRecs(t, app, "slow")) == 0 })
	app.stopJobs()
	if peak.Load() != 2 {
		t.Errorf("peak = %d, want 2", peak.Load())
	}
}

// A Cron job runs at each match of the app's clock and its row moves to the next one.
func TestJobCron(t *testing.T) {
	var runs atomic.Int32
	app := newApp(t, nil, func(app *App) {
		Job(app, "nightly", JobOpts{Cron: "0 4 * * *"}, func(c *Ctx, _ struct{}) (string, error) {
			runs.Add(1)
			return "", nil
		})
	})
	at := time.Date(2026, 12, 1, 3, 59, 0, 0, time.UTC)
	app.SetClock(func() time.Time { return at })
	workJobs(t, app)
	if got := jobRecs(t, app, "nightly"); runs.Load() != 0 || len(got) != 1 || !got[0].RunAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("before 04:00: %d runs, rows %+v, want one row due at 04:00", runs.Load(), got)
	}
	at = at.Add(90 * time.Second)
	workJobs(t, app)
	workJobs(t, app)
	next := time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)
	if got := jobRecs(t, app, "nightly"); runs.Load() != 1 || !got[0].RunAt.Equal(next) || got[0].Status != jobDone {
		t.Fatalf("at 04:00:30: %d runs, row %+v, want one run and the next at %s", runs.Load(), got[0], next)
	}
	at = next
	workJobs(t, app)
	if runs.Load() != 2 {
		t.Errorf("the next day: %d runs, want 2", runs.Load())
	}
}
