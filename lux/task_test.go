package lux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dux/lux-go/lux/luxtest"
	"github.com/dux/lux-go/lux/schedule"
	"github.com/jackc/pgx/v5/pgxpool"
)

// twoApps are two apps on one schema, as two serving processes, each with the tasks register
// adds.
func twoApps(t *testing.T, register func(*App)) (*App, *App) {
	t.Helper()
	var pc *pgxpool.Config
	first := newApp(t, func(c *pgxpool.Config) { pc = c }, register)
	second := openApp(t, first.Config, pc)
	register(second)
	return first, second
}

// runs is every run of task, oldest first.
func runs(t *testing.T, app *App, task string) []*taskRun {
	t.Helper()
	out, err := app.queryRuns(context.Background(), `SELECT `+runColumns+` FROM lux_task_runs WHERE task = $1 ORDER BY created_at, due_at`, task)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// tick runs one round of app's runner at now and waits for the runs it started.
func tick(app *App, at time.Time) {
	r := app.tasksRunner()
	r.now = func() time.Time { return at }
	r.tick(context.Background())
	r.wg.Wait()
}

func output(t *testing.T, app *App, ref string) string {
	t.Helper()
	var out string
	if err := app.pool.QueryRow(context.Background(), "SELECT output FROM lux_task_runs WHERE ref = $1", ref).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTaskScheduleRunsOncePerSlot(t *testing.T) {
	var count atomic.Int32
	a1, a2 := twoApps(t, func(app *App) {
		Task(app, TaskSpec{Name: "sweep", Schedule: "every 1h"}, func(c *Ctx, _ struct{}) error {
			count.Add(1)
			return nil
		})
	})
	a1.tasksRunner()
	a2.tasksRunner() // booted: an "every" task's first slot is its runner's boot
	start := now()
	var wg sync.WaitGroup
	for _, app := range []*App{a1, a2} {
		wg.Go(func() { tick(app, start) })
	}
	wg.Wait()
	if n := count.Load(); n != 1 {
		t.Fatalf("two processes on a first start ran the task %d times, want 1", n)
	}
	tick(a1, start.Add(time.Minute))
	tick(a2, start.Add(time.Minute))
	if n := count.Load(); n != 1 {
		t.Fatalf("before the next slot the task ran %d times, want 1", n)
	}
	tick(a2, start.Add(61*time.Minute))
	got := runs(t, a1, "sweep")
	if n := count.Load(); n != 2 || len(got) != 2 {
		t.Fatalf("after an hour: %d runs, %d rows, want 2", n, len(got))
	}
	if got[1].Trigger != triggerSchedule || got[1].Status != runOK || !got[1].DueAt.Equal(got[0].DueAt.Add(time.Hour)) {
		t.Errorf("second run = %+v, want an ok schedule run one hour after the first slot", got[1])
	}
}

func TestTaskMissedSlotsRunOnce(t *testing.T) {
	var count atomic.Int32
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "sweep", Schedule: "every 1h"}, func(c *Ctx, _ struct{}) error {
			count.Add(1)
			return nil
		})
	})
	at := now()
	last := at.Add(-5*time.Hour - 30*time.Minute)
	if _, err := app.pool.Exec(context.Background(), `INSERT INTO lux_task_runs (ref, task, trigger, status, due_at, ended_at)
		VALUES ($1, 'sweep', 'schedule', 'ok', $2, $2)`, newRef(), last); err != nil {
		t.Fatal(err)
	}
	tick(app, at)
	got := runs(t, app, "sweep")
	if count.Load() != 1 || len(got) != 2 {
		t.Fatalf("five missed slots: %d runs, %d rows, want one catch-up run", count.Load(), len(got))
	}
	if want := last.Add(5 * time.Hour); !got[1].DueAt.Equal(want) {
		t.Errorf("catch-up slot = %s, want the latest missed one %s", got[1].DueAt, want)
	}
}

func TestLatestCronSlot(t *testing.T) {
	s, err := schedule.Parse("0 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	slot := time.Date(2026, 1, 1, 3, 0, 0, 0, time.Local)
	now := time.Date(2026, 1, 4, 10, 0, 0, 0, time.Local)
	if got, want := latestSlot(s, slot, now), time.Date(2026, 1, 4, 3, 0, 0, 0, time.Local); !got.Equal(want) {
		t.Errorf("latestSlot = %s, want %s", got, want)
	}
}

func TestTaskRunsOneAtATime(t *testing.T) {
	started, release := make(chan struct{}, 2), make(chan struct{})
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "slow"}, func(c *Ctx, _ struct{}) error {
			started <- struct{}{}
			<-release
			return nil
		})
	})
	for range 2 {
		if _, err := system(app).Enqueue("slow", nil); err != nil {
			t.Fatal(err)
		}
	}
	r := app.tasksRunner()
	r.tick(context.Background())
	<-started
	r.tick(context.Background())
	statuses := func() string {
		var s []string
		for _, run := range runs(t, app, "slow") {
			s = append(s, run.Status)
		}
		return strings.Join(s, ",")
	}
	if got := statuses(); got != "running,queued" {
		t.Fatalf("statuses while the first runs = %s, want running,queued", got)
	}
	close(release)
	r.wg.Wait()
	tick(app, now())
	if got := statuses(); got != "ok,ok" {
		t.Fatalf("statuses = %s, want ok,ok", got)
	}
}

func TestTaskRetriesAndLogsExceptions(t *testing.T) {
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "flaky", Retries: 2}, func(c *Ctx, _ struct{}) error {
			return errors.New("boom 42")
		})
	})
	app.Config.ExceptionsLog = filepath.Join(t.TempDir(), "app.exceptions.log")
	start := now()
	app.tasksRunner().now = func() time.Time { return start }
	if err := app.RunTask(context.Background(), "flaky", nil); err == nil || !strings.Contains(err.Error(), "boom 42") {
		t.Fatalf("RunTask = %v, want the task's error", err)
	}
	got := runs(t, app, "flaky")
	if len(got) != 2 || got[0].Status != runFailed || got[0].Error != "boom 42" || got[1].Status != runQueued ||
		got[1].Trigger != triggerRetry || got[1].Attempt != 2 || !got[1].DueAt.Equal(start.Add(time.Minute)) {
		t.Fatalf("after one failure: %+v %+v", got[0], got[1])
	}
	tick(app, start.Add(2*time.Minute)) // attempt 2 fails, attempt 3 waits 2m
	tick(app, start.Add(5*time.Minute)) // attempt 3 fails, no retries left
	got = runs(t, app, "flaky")
	if len(got) != 3 || got[2].Attempt != 3 || got[2].Status != runFailed {
		t.Fatalf("got %d runs, last %+v, want 3 failed attempts", len(got), got[len(got)-1])
	}
	logged, err := os.ReadFile(app.Config.ExceptionsLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"description":"task flaky"`) || !strings.Contains(lines[0], `"tags":["task"]`) {
		t.Errorf("exceptions log = %s", logged)
	}
}

func TestTaskEndings(t *testing.T) {
	started := make(chan struct{}, 1)
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "slow", Timeout: 20 * time.Millisecond}, func(c *Ctx, _ struct{}) error {
			<-c.Context().Done()
			return c.Context().Err()
		})
		Task(app, TaskSpec{Name: "crash"}, func(c *Ctx, _ struct{}) error {
			panic("kaboom")
		})
		Task(app, TaskSpec{Name: "wait"}, func(c *Ctx, _ struct{}) error {
			started <- struct{}{}
			<-c.Context().Done()
			return c.Context().Err()
		})
	})
	ctx := context.Background()
	if err := app.RunTask(ctx, "slow", nil); err == nil {
		t.Fatal("a timed out run returned no error")
	}
	if run := runs(t, app, "slow")[0]; run.Status != runTimeout || run.Error != "timed out after 20ms" {
		t.Errorf("timed out run: %s %q", run.Status, run.Error)
	}
	_ = app.RunTask(ctx, "crash", nil)
	if run := runs(t, app, "crash")[0]; run.Status != runFailed || !strings.HasPrefix(run.Error, "panic: kaboom") || !strings.Contains(run.Error, "task_test.go") {
		t.Errorf("panicked run: %s %q", run.Status, run.Error)
	}
	ref, err := system(app).Enqueue("wait", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := app.tasksRunner()
	r.tick(ctx)
	<-started
	app.taskNotified("cancel:" + ref)
	r.wg.Wait()
	if run := runs(t, app, "wait")[0]; run.Status != runCanceled || run.Error != errTaskCanceled.Error() {
		t.Errorf("canceled run: %s %q", run.Status, run.Error)
	}
}

func TestTaskReapsRunsWithoutHeartbeat(t *testing.T) {
	var count atomic.Int32
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "job", Retries: 1}, func(c *Ctx, _ struct{}) error {
			count.Add(1)
			return nil
		})
	})
	at := now()
	ref := newRef()
	if _, err := app.pool.Exec(context.Background(), `INSERT INTO lux_task_runs (ref, task, trigger, status, due_at, started_at, beat_at, host)
		VALUES ($1, 'job', 'enqueue', 'running', $2, $2, $2, 'gone pid 1')`, ref, at.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	tick(app, at)
	got := runs(t, app, "job")
	if len(got) != 2 || got[0].Status != runInterrupted || !strings.HasPrefix(got[0].Error, "no heartbeat from gone pid 1 since") {
		t.Fatalf("stale run: %+v", got[0])
	}
	if got[1].Attempt != 2 || got[1].Status != runQueued || !got[1].DueAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("retry of the stale run: %+v", got[1])
	}
	tick(app, at.Add(2*time.Minute))
	if got := runs(t, app, "job"); got[1].Status != runOK || count.Load() != 1 {
		t.Errorf("retry after its backoff: %s, %d runs", got[1].Status, count.Load())
	}
}

func TestTaskRunnerLoopAndShutdown(t *testing.T) {
	started := make(chan struct{}, 1)
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "watch", Schedule: "every 1h"}, func(c *Ctx, _ struct{}) error {
			started <- struct{}{}
			<-c.Context().Done()
			return c.Context().Err()
		})
	})
	app.startTasks()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the runner loop did not start the due task")
	}
	app.stopTasks()
	if run := runs(t, app, "watch")[0]; run.Status != runInterrupted || run.Error != errTaskShutdown.Error() {
		t.Errorf("run stopped by shutdown: %s %q", run.Status, run.Error)
	}
}

func TestTaskEnqueue(t *testing.T) {
	var seen atomic.Int32
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "report"}, func(c *Ctx, p struct {
			N int `json:"n"`
		}) error {
			seen.Store(int32(p.N))
			return nil
		})
	})
	u := createUser(t, app, "ann@example.com", "Ann")
	c := as(app, u)
	errRollback := errors.New("rollback")
	err := Tx(c, func(c *Ctx) error {
		if _, err := c.Enqueue("report", map[string]int{"n": 1}); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) || len(runs(t, app, "report")) != 0 {
		t.Fatalf("a rolled back Enqueue left a run (err %v)", err)
	}
	if err := Tx(c, func(c *Ctx) error {
		_, err := c.Enqueue("report", map[string]int{"n": 3})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := runs(t, app, "report")
	if len(got) != 1 || got[0].Status != runQueued || got[0].Trigger != triggerEnqueue || got[0].CreatorRef != u.Ref || string(got[0].Params) != `{"n": 3}` {
		t.Fatalf("queued run = %+v (params %s)", got[0], got[0].Params)
	}
	tick(app, now())
	if seen.Load() != 3 {
		t.Errorf("the task got n = %d, want 3", seen.Load())
	}
	var e *Error
	if _, err := c.Enqueue("report", map[string]int{"m": 1}); !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		t.Errorf("Enqueue with an unknown param = %v, want a 400", err)
	}
	if _, err := c.Enqueue("nope", nil); err == nil {
		t.Error("Enqueue of an unknown task succeeded")
	}
}

func TestTaskPruneKeepsEachTasksLatest(t *testing.T) {
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "rare"}, func(c *Ctx, _ struct{}) error { return nil })
	})
	at := now()
	insert := func(task string, age time.Duration) string {
		ref, ended := newRef(), at.Add(-age)
		if _, err := app.pool.Exec(context.Background(), `INSERT INTO lux_task_runs (ref, task, trigger, status, due_at, ended_at, created_at)
			VALUES ($1, $2, 'manual', 'ok', $3, $3, $3)`, ref, task, ended); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	insert("rare", 30*24*time.Hour)
	latest := insert("rare", 20*24*time.Hour)
	insert("gone", 20*24*time.Hour)
	if err := app.tasksRunner().prune(context.Background(), at); err != nil {
		t.Fatal(err)
	}
	if got := runs(t, app, "rare"); len(got) != 1 || got[0].Ref != latest {
		t.Errorf("rare runs after prune = %d, want only the latest", len(got))
	}
	if got := runs(t, app, "gone"); len(got) != 0 {
		t.Errorf("an unregistered task's old run survived the prune")
	}
}

func TestTaskOutput(t *testing.T) {
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "echo"}, func(c *Ctx, _ struct{}) error {
			c.Logf("checked %d domains", 3)
			fmt.Fprint(c.LogWriter(), "line a\nline b\ntail")
			return nil
		})
		Task(app, TaskSpec{Name: "chatty"}, func(c *Ctx, _ struct{}) error {
			line := strings.Repeat("x", 1000)
			for range 300 {
				c.Logf("%s", line)
			}
			return errors.New("too loud")
		})
	})
	app.Config.Tasks.LogDir = t.TempDir()
	var term bytes.Buffer
	if err := app.runTaskNow(context.Background(), "echo", nil, &term); err != nil {
		t.Fatal(err)
	}
	run := runs(t, app, "echo")[0]
	stamp := `\d\d:\d\d:\d\d `
	if !regexp.MustCompile(`^` + stamp + `checked 3 domains\n` + stamp + `line a\n` + stamp + `line b\n` + stamp + `tail\n$`).MatchString(output(t, app, run.Ref)) {
		t.Errorf("output = %q", output(t, app, run.Ref))
	}
	file, err := os.ReadFile(filepath.Join(app.Config.Tasks.LogDir, "echo.log"))
	if err != nil {
		t.Fatal(err)
	}
	fileRe := `^\S+Z echo run=` + run.Ref + ` cli start\n(  ` + stamp + `\S.*\n){4}  ` + stamp + `ok \S+\n$`
	if !regexp.MustCompile(fileRe).Match(file) {
		t.Errorf("log file = %q", file)
	}
	if !strings.Contains(term.String(), "checked 3 domains") || !strings.Contains(term.String(), " ok ") {
		t.Errorf("terminal = %q", term.String())
	}

	_ = app.RunTask(context.Background(), "chatty", nil)
	out := output(t, app, runs(t, app, "chatty")[0].Ref)
	if len(out) > maxTaskOutput+100 || !strings.HasSuffix(out, "[output cut at 256 KB; the log file has the rest]\n") {
		t.Errorf("capped output: %d bytes, ends %q", len(out), out[len(out)-60:])
	}
	file, err = os.ReadFile(filepath.Join(app.Config.Tasks.LogDir, "chatty.log"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(file), "\n"); n != 302 || !strings.Contains(string(file), "failed after ") {
		t.Errorf("chatty.log has %d lines, want start, 300 lines and the failure", n)
	}
}

func TestTaskViewer(t *testing.T) {
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "echo", Summary: "says hi", Schedule: "every 1h"}, func(c *Ctx, _ struct{}) error { return nil })
		app.Get(luxtest.CSRFPath, func(c *Ctx) error { return c.Text(200, c.CSRF()) })
	})
	app.Config.AdminEmails = []string{"Admin@Example.com"}
	admin := createUser(t, app, "admin@example.com", "Admin")
	createUser(t, app, "bob@example.com", "Bob")
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	const base = "http://lvh.me:3000/lux/tasks"

	guest := luxtest.NewBrowser(t, srv)
	if res := guest.Get(base); res.Status != http.StatusFound || res.Location != "/authcog?redirect_to=%2Flux%2Ftasks" {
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
	if res.Status != http.StatusOK || !strings.Contains(res.Body, ">echo</b>") || !strings.Contains(res.Body, "says hi") || !strings.Contains(res.Body, "every 1h") {
		t.Fatalf("overview: %d %s", res.Status, res.Body)
	}
	req, _ := http.NewRequest(http.MethodPost, base+"/echo/run", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res := b.Do(req); res.Status != http.StatusForbidden {
		t.Fatalf("Run without the CSRF token: %d, want 403", res.Status)
	}
	res = b.Post(base+"/echo/run", url.Values{})
	got := runs(t, app, "echo")
	if res.Status != http.StatusFound || len(got) != 1 || res.Location != "/lux/tasks/run/"+got[0].Ref {
		t.Fatalf("Run: %d %q, %d runs", res.Status, res.Location, len(got))
	}
	if got[0].Status != runQueued || got[0].Trigger != triggerManual || got[0].CreatorRef != admin.Ref {
		t.Errorf("queued run = %+v", got[0])
	}
	res = b.Get("http://lvh.me:3000" + res.Location)
	if res.Status != http.StatusOK || !strings.Contains(res.Body, got[0].Ref) || !strings.Contains(res.Body, `http-equiv="refresh"`) {
		t.Errorf("run page: %d %s", res.Status, res.Body)
	}
	if res := b.Post(base+"/run/"+got[0].Ref+"/cancel", url.Values{}); res.Status != http.StatusFound {
		t.Fatalf("Cancel: %d", res.Status)
	}
	if run := runs(t, app, "echo")[0]; run.Status != runCanceled {
		t.Errorf("canceled queued run is %s", run.Status)
	}
	if res := b.Get(base + "/nope"); res.Status != http.StatusNotFound {
		t.Errorf("unknown task: %d, want 404", res.Status)
	}

	app.Config.Tasks.Subdomain = "tasks"
	if res := b.Get(base); res.Status != http.StatusNotFound {
		t.Errorf("with tasks.subdomain, the root host: %d, want 404", res.Status)
	}
	if res := guest.Get("http://tasks.lvh.me:3000/lux/tasks"); res.Status != http.StatusFound {
		t.Errorf("with tasks.subdomain, tasks.<host>: %d, want the sign-in redirect", res.Status)
	}
}

func TestTaskCommands(t *testing.T) {
	app := newApp(t, nil, func(app *App) {
		Task(app, TaskSpec{Name: "echo", Schedule: "0 3 * * *"}, func(c *Ctx, _ struct{}) error { return nil })
		Task(app, TaskSpec{Name: "adhoc"}, func(c *Ctx, _ struct{}) error { return nil })
	})
	ctx := context.Background()
	if err := app.RunTask(ctx, "adhoc", nil); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := app.printTasks(ctx, &out); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^echo\s+0 3 \* \* \*\s+never\s+in \d+[mh]$`).MatchString(out.String()) ||
		!regexp.MustCompile(`(?m)^adhoc\s+on demand\s+ok \d+s ago \(\S+\)\s+-$`).MatchString(out.String()) {
		t.Errorf("bin/app tasks =\n%s", out.String())
	}
	if _, err := app.pool.Exec(ctx, `INSERT INTO lux_task_runs (ref, task, trigger, status, due_at, beat_at)
		VALUES ($1, 'adhoc', 'manual', 'running', now(), now())`, newRef()); err != nil {
		t.Fatal(err)
	}
	if err := app.RunTask(ctx, "adhoc", nil); err == nil || !strings.Contains(err.Error(), "running already") {
		t.Errorf("RunTask of a running task = %v", err)
	}
}

func TestTaskRegistrationPanics(t *testing.T) {
	app := newApp(t, nil, nil)
	for name, spec := range map[string]TaskSpec{
		"bad name":     {Name: "Bad Name"},
		"bad schedule": {Name: "x", Schedule: "every often"},
		"negative":     {Name: "y", Retries: -1},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			Task(app, spec, func(c *Ctx, _ struct{}) error { return nil })
		}()
	}
}
