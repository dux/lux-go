package lux

// A task run's output: what c.Logf and c.LogWriter write, kept for lux_task_runs.output (the
// viewer) and appended to <tasks.log_dir>/<task>.log (dboss tails every *.log under ./log).

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// maxTaskOutput caps the output a run keeps in the database; the log file gets all of it.
const maxTaskOutput = 256 << 10

// Logf writes one line to the output of the task run c belongs to (see Task); outside a task it
// goes to slog.
func (c *Ctx) Logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if c.run != nil {
		c.run.line(msg)
		return
	}
	slog.Info(msg)
}

// LogWriter is an io.Writer onto the same output, line by line, for a command's stdout and
// stderr (exec.Cmd); outside a task its lines go to slog.
func (c *Ctx) LogWriter() io.Writer {
	if c.run != nil {
		return &c.run.w
	}
	return &lineWriter{emit: func(s string) { slog.Info(s) }}
}

// lineWriter hands every complete line written to it to emit; Flush emits an unfinished last
// line.
type lineWriter struct {
	mu   sync.Mutex
	buf  []byte
	emit func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.emit(strings.TrimRight(string(w.buf[:i]), "\r"))
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *lineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.emit(string(w.buf))
		w.buf = nil
	}
}

// runLog is one run's output. In the log file a run is one block: its start line, then every
// output line indented, so dboss folds the run into one row (and grades it an error when the
// last line says so).
//
//	2026-11-30T04:30:00Z verify-domains run=k3x9... schedule start
//	  04:30:00 checked 12 domains
//	  04:30:02 ok 2.1s
type runLog struct {
	w    lineWriter // c.LogWriter
	file *os.File   // nil without tasks.log_dir
	echo io.Writer  // bin/app task: the terminal

	mu    sync.Mutex
	out   strings.Builder // for lux_task_runs.output
	full  bool            // out reached maxTaskOutput
	dirty bool            // out changed since the last snapshot
}

func (a *App) openRunLog(run *taskRun, echo io.Writer) *runLog {
	l := &runLog{file: a.taskFiles.open(a.Config.Tasks.LogDir, run.Task), echo: echo}
	l.w.emit = l.line
	start := fmt.Sprintf("%s %s run=%s %s start", time.Now().UTC().Format(time.RFC3339), run.Task, run.Ref, run.Trigger)
	if run.Attempt > 1 {
		start += fmt.Sprintf(" (attempt %d)", run.Attempt)
	}
	l.write(start, start)
	return l
}

// line adds an output line, one per line of text.
func (l *runLog) line(text string) {
	stamp := time.Now().UTC().Format("15:04:05") + " "
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		entry := stamp + s
		l.keep(entry)
		l.write("  "+entry, entry)
	}
}

// end writes the run's last line to the file and the terminal: its status and time, and the
// error with its stack indented under it.
func (l *runLog) end(status string, took time.Duration, errText string) {
	l.w.Flush()
	msg := status + " " + roundDuration(took)
	if errText != "" {
		msg = status + " after " + roundDuration(took) + ": " + errText
	}
	lines := strings.Split(msg, "\n")
	lines[0] = time.Now().UTC().Format("15:04:05") + " " + lines[0]
	for _, s := range lines {
		l.write("  "+s, s)
	}
}

// keep appends entry to the database copy, until it is full.
func (l *runLog) keep(entry string) {
	if l.full {
		return
	}
	if l.out.Len()+len(entry)+1 > maxTaskOutput {
		l.out.WriteString("[output cut at 256 KB; the log file has the rest]\n")
		l.full, l.dirty = true, true
		return
	}
	l.out.WriteString(entry)
	l.out.WriteByte('\n')
	l.dirty = true
}

// write puts one line in the log file and on the terminal: one Write each, so O_APPEND keeps
// lines whole.
func (l *runLog) write(fileLine, echoLine string) {
	if l.file != nil {
		if _, err := l.file.WriteString(fileLine + "\n"); err != nil {
			slog.Error("lux: task log", "file", l.file.Name(), "err", err)
		}
	}
	if l.echo != nil {
		_, _ = io.WriteString(l.echo, echoLine+"\n")
	}
}

// snapshot is the output kept so far, and whether it changed since the last call.
func (l *runLog) snapshot() (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	dirty := l.dirty
	l.dirty = false
	return l.out.String(), dirty
}

// taskFiles holds one open log file per task for the life of the process: dboss cuts the head of
// a file it has read in place, so the file is only ever appended to, never renamed or reopened.
type taskFiles struct {
	mu sync.Mutex
	m  map[string]*os.File
}

// open is the task's log file under dir, nil when dir is "" or the file can't be opened.
func (f *taskFiles) open(dir, task string) *os.File {
	if dir == "" {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if file := f.m[task]; file != nil {
		return file
	}
	path := filepath.Join(dir, task+".log")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		slog.Error("lux: task log", "dir", dir, "err", err)
		return nil
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Error("lux: task log", "file", path, "err", err)
		return nil
	}
	if f.m == nil {
		f.m = map[string]*os.File{}
	}
	f.m[task] = file
	return file
}

func (f *taskFiles) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, file := range f.m {
		_ = file.Close()
	}
	f.m = nil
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
