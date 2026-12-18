package lux

// The job log: one file, jobs.log (log/lux_job.log), like LuxJob's. Every line is
// "<UTC time> [<job>] <text>": how each run ended and what c.Logf wrote. dboss ingests it with
// the app's other files under ./log and cuts its head in place, so lux opens it once and only
// appends; the viewer shows its tail.

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// jobRun marks a Ctx as a job's: c.Logf writes to the job log.
type jobRun struct {
	name string
	echo io.Writer // bin/app lux job: the terminal
}

// Logf writes one line to the job log under the name of the job c runs (see Job); outside a job
// it goes to slog.
func (c *Ctx) Logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if c.job != nil {
		c.App.logJob(c.job.name, msg, c.job.echo)
		return
	}
	slog.Info(msg)
}

// logJob writes text to the job log as the job name's, a line per line of text, and to echo.
func (a *App) logJob(name, text string, echo io.Writer) {
	stamp := time.Now().UTC().Format(time.RFC3339)
	var b strings.Builder
	for _, s := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		fmt.Fprintf(&b, "%s [%s] %s\n", stamp, name, s)
	}
	a.jobLog.write(a.Config.Jobs.Log, b.String())
	if echo != nil {
		_, _ = io.WriteString(echo, b.String())
	}
}

// jobLogFile is the job log, open for the life of the process.
type jobLogFile struct {
	mu   sync.Mutex
	file *os.File
}

// write appends s with one Write, so O_APPEND keeps lines whole; path "" is no file.
func (l *jobLogFile) write(path, s string) {
	if path == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			slog.Error("lux: job log", "err", err)
			return
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			slog.Error("lux: job log", "err", err)
			return
		}
		l.file = f
	}
	if _, err := l.file.WriteString(s); err != nil {
		slog.Error("lux: job log", "file", path, "err", err)
	}
}

func (l *jobLogFile) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}

// jobLogLine is a parsed line of the job log.
type jobLogLine struct {
	At   time.Time // zero when the line has no time
	Job  string
	Text string
}

// Failed is true for a line that reports a failed run.
func (l jobLogLine) Failed() bool {
	return strings.HasPrefix(l.Text, "ERROR") || strings.HasPrefix(l.Text, "UNHANDLED") || strings.HasPrefix(l.Text, "PERMANENTLY FAILED")
}

// jobLogTailBytes is how much of the end of the job log the viewer reads.
const jobLogTailBytes = 1 << 20

// jobLogTail is the last n lines of the job log, of the job name or of every job (""), newest
// first.
func (a *App) jobLogTail(name string, n int) []jobLogLine {
	path := a.Config.Jobs.Log
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	off := max(0, st.Size()-jobLogTailBytes)
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return nil
	}
	lines := strings.Split(string(buf), "\n")
	if off > 0 {
		lines = lines[1:] // cut mid-line
	}
	var out []jobLogLine
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		if lines[i] == "" {
			continue
		}
		l := parseJobLogLine(lines[i])
		if name == "" || l.Job == name {
			out = append(out, l)
		}
	}
	return out
}

func parseJobLogLine(s string) jobLogLine {
	stamp, rest, ok := strings.Cut(s, " [")
	at, err := time.Parse(time.RFC3339, stamp)
	if !ok || err != nil {
		return jobLogLine{Text: s}
	}
	job, text, ok := strings.Cut(rest, "] ")
	if !ok {
		return jobLogLine{Text: s}
	}
	return jobLogLine{At: at, Job: job, Text: text}
}
