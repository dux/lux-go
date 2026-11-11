package asset

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, body string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestURLAndTag(t *testing.T) {
	dir := t.TempDir()
	at := time.Unix(1700000000, 0)
	write(t, filepath.Join(dir, "assets/plain.js"), "x", at)
	if got := URL(dir, "plain.js", true); got != "/assets/plain.js?v="+strconv.FormatInt(at.Unix(), 10) {
		t.Errorf("unbuilt URL = %q", got)
	}
	if got := URL(dir, "nope.js", true); got != "/assets/nope.js" {
		t.Errorf("missing URL = %q", got)
	}
	write(t, filepath.Join(dir, "manifest.json"), `{"app.js": "app.abc.js", "app.css": "app.\"x.css"}`, at)
	if got := Tag(dir, "app.js", true); got != `<script src="/assets/app.abc.js"></script>` {
		t.Errorf("js Tag = %q", got)
	}
	if got := Tag(dir, "app.css", true); got != `<link rel="stylesheet" href="/assets/app.&#34;x.css" />` {
		t.Errorf("css Tag = %q", got)
	}

	// development re-reads a changed manifest, production keeps its first read
	prod := t.TempDir()
	write(t, filepath.Join(prod, "manifest.json"), `{"app.js": "app.1.js"}`, at)
	for _, d := range []string{dir, prod} {
		if _, ok := Hashed(d, "app.js", d == dir); !ok {
			t.Fatalf("%s: no entry", d)
		}
		write(t, filepath.Join(d, "manifest.json"), `{"app.js": "app.2.js"}`, at.Add(time.Hour))
	}
	if got := URL(dir, "app.js", true); got != "/assets/app.2.js" {
		t.Errorf("development after a build = %q", got)
	}
	if got := URL(prod, "app.js", false); got != "/assets/app.1.js" {
		t.Errorf("production after a build = %q", got)
	}
}

func TestFaviconTags(t *testing.T) {
	dir := t.TempDir()
	if got := FaviconTags(dir, true); got != "" {
		t.Errorf("without favicon.svg = %q", got)
	}
	write(t, filepath.Join(dir, "favicon.svg"), "<svg/>", time.Unix(1700000000, 0))
	write(t, filepath.Join(dir, "manifest.json"), `{"apple-touch-icon.png": "apple.1.png"}`, time.Unix(1700000000, 0))
	got := FaviconTags(dir, true)
	// sha1("<svg/>")[:8]
	want := strings.Join([]string{
		`<link rel="icon" href="/favicon.ico?v=1c3ba3b8" sizes="32x32" />`,
		`<link rel="icon" href="/favicon.svg?v=1c3ba3b8" type="image/svg+xml" />`,
		`<link rel="apple-touch-icon" href="/assets/apple.1.png" />`,
	}, "\n")
	if got != want {
		t.Errorf("FaviconTags = %q, want %q", got, want)
	}
	write(t, filepath.Join(dir, "favicon.svg"), "<svg></svg>", time.Unix(1700003600, 0))
	if again := FaviconTags(dir, false); again == got || !strings.Contains(again, "?v=") {
		t.Errorf("changed favicon kept its version: %q", again)
	}
}
