package locale

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		writeFile(t, dir, name, body, time.Now())
	}
	return dir
}

// writeFile writes dir/name with mtime at, so a rewrite within the same clock tick still counts.
func writeFile(t *testing.T, dir, name, body string, at time.Time) {
	t.Helper()
	path := filepath.Join(dir, name)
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

// Both modes answer the same, from .txt and .yaml alike, falling back across formats.
func TestT(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"auth/en.txt":  "title Sign in\nhello Hi %{name}\nonly_en  two spaces\n\n# a comment\n  indented\tTabbed value\nurl https://x.test\r\nempty\n",
		"auth/hr.yaml": "title: Prijava\nhello: Bok %{name}\n",
		"main/en.yaml": "# a comment\nprofile:\n  title: Profile\ngreet: \"%{name} is here\"\nterms: |\n  Line one\n  line two\nversion: 1.0\nanswer: yes\nempty:\nnone: null\n",
		"main/hr.txt":  "profile.title Profil\n",
		"notes.txt":    "title not a topic\n",
	})
	for _, reload := range []bool{false, true} {
		cat := New(dir, "en", reload)
		for _, tc := range []struct {
			name, lang, key string
			args            []any
			want            string
		}{
			{"default language", "en", "auth.title", nil, "Sign in"},
			{"yaml file", "hr", "auth.title", nil, "Prijava"},
			{"interpolation", "hr", "auth.hello", []any{"name", "Ana"}, "Bok Ana"},
			{"yaml falls back to txt", "hr", "auth.only_en", nil, " two spaces"},
			{"colon in the value", "en", "auth.url", nil, "https://x.test"},
			{"tab separator", "en", "auth.indented", nil, "Tabbed value"},
			{"key without a value", "en", "auth.empty", []any{"fallback", "x"}, ""},
			{"nested yaml", "en", "main.profile.title", nil, "Profile"},
			{"dotted txt key", "hr", "main.profile.title", nil, "Profil"},
			{"txt falls back to yaml", "hr", "main.greet", []any{"name", "Ana"}, "Ana is here"},
			{"block text", "en", "main.terms", nil, "Line one\nline two\n"},
			{"number as written", "en", "main.version", nil, "1.0"},
			{"yes as written", "en", "main.answer", nil, "yes"},
			{"empty value", "en", "main.empty", []any{"fallback", "x"}, ""},
			{"null value", "en", "main.none", []any{"fallback", "x"}, ""},
			{"map is not a value", "en", "main.profile", nil, "[main.profile]"},
			{"missing", "hr", "auth.nope", nil, "[auth.nope]"},
			{"missing topic", "en", "nope.title", nil, "[nope.title]"},
			{"file outside a topic", "en", "notes.title", nil, "[notes.title]"},
			{"not namespaced", "en", "title", nil, "[title]"},
			{"fallback arg", "hr", "auth.nope", []any{"fallback", "Hey %{name}", "name", "Jo"}, "Hey Jo"},
			{"fallback unused when found", "en", "auth.title", []any{"fallback", "x"}, "Sign in"},
			{"unknown var stays", "en", "auth.hello", []any{"who", "x"}, "Hi %{name}"},
			{"one pass", "en", "auth.hello", []any{"name", "%{who}", "who", "x"}, "Hi %{who}"},
			{"fallback is not a var", "en", "auth.nope", []any{"fallback", "%{fallback} %{a}", "a", "b"}, "%{fallback} b"},
		} {
			if got := cat.T(tc.lang, tc.key, tc.args...); got != tc.want {
				t.Errorf("reload=%v %s: T(%q, %q, %v) = %q, want %q", reload, tc.name, tc.lang, tc.key, tc.args, got, tc.want)
			}
		}
		if got, want := cat.Keys("auth", "en"), []string{"empty", "hello", "indented", "only_en", "title", "url"}; !slices.Equal(got, want) {
			t.Errorf("reload=%v Keys(auth, en) = %q, want %q", reload, got, want)
		}
		if got := cat.Keys("auth", "de"); got != nil {
			t.Errorf("reload=%v Keys without a file = %q", reload, got)
		}
		if got, want := cat.Topic("main", "hr"), map[string]string{"profile.title": "Profil", "greet": "%{name} is here", "terms": "Line one\nline two\n", "version": "1.0", "answer": "yes", "empty": "", "none": ""}; !maps.Equal(got, want) {
			t.Errorf("reload=%v Topic(main, hr) = %q, want %q", reload, got, want)
		}
		// nope/../auth/en.txt would be auth/en.txt
		for _, args := range [][2]string{{"nope", "en"}, {"..", "en"}, {"nope", "../auth/en"}} {
			if got := cat.Topic(args[0], args[1]); got != nil {
				t.Errorf("reload=%v Topic(%q, %q) = %q, want nil", reload, args[0], args[1], got)
			}
		}
	}
}

// Check lists every topic whose languages do not ship the same keys, and every missing file.
func TestCheck(t *testing.T) {
	ok := writeFiles(t, map[string]string{
		"auth/en.txt":  "title Sign in\nhello Hi\n",
		"auth/hr.yaml": "hello: Bok\ntitle: Prijava\n",
	})
	if err := Check(ok); err != nil {
		t.Errorf("matching files: %v", err)
	}
	bad := writeFiles(t, map[string]string{
		"auth/en.txt":  "title Sign in\nhello Hi\n",
		"auth/hr.yaml": "title: Prijava\nextra: x\n",
		"main/en.txt":  "title Home\n",
	})
	want := "auth/en lacks extra\n  auth/hr lacks hello\n  main/hr: no file"
	if err := Check(bad); err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("Check = %v, want it to end with %q", err, want)
	}
	// a required language with no file in any topic
	if err := Check(ok, "en", "hr", "de"); err == nil || !strings.HasSuffix(err.Error(), "auth/de: no file") {
		t.Errorf("Check with de required = %v", err)
	}
	if err := Check(writeFiles(t, map[string]string{"main/en.yaml": "a: [\n"})); err == nil || !strings.Contains(err.Error(), "main/en.yaml") {
		t.Errorf("broken file = %v", err)
	}
	if err := Check(filepath.Join(t.TempDir(), "none")); err == nil || !strings.Contains(err.Error(), "no translations") {
		t.Errorf("missing dir = %v", err)
	}
}

// A file that does not parse, or a topic with both formats for one language, fails Load, and its
// lookups show the marker.
func TestLoadRefusesABrokenFile(t *testing.T) {
	for want, files := range map[string]map[string]string{
		"main/en.yaml: yaml: line":                      {"main/en.yaml": "a: [\n"},
		"main/en.yaml: line 3: b must be text or a map": {"main/en.yaml": "a: x\nb:\n  - one\n"},
		"main/en.yaml: line 4: a key must be plain":     {"main/en.yaml": "base: &b\n  x: 1\nother:\n  <<: *b\n"},
		"main/en.yaml: line 3: a.b is defined twice":    {"main/en.yaml": "a:\n  b: x\na.b: y\n"},
		"main/en.yaml: line 1: the file must be a map":  {"main/en.yaml": "- a\n"},
		"main/en.yaml both exist, keep one":             {"main/en.txt": "a x\n", "main/en.yaml": "a: y\n"},
		`main/en.txt: line 3: key "b:" ends with ":"`:   {"main/en.txt": "a x\n\nb: y\n"},
	} {
		cat := New(writeFiles(t, files), "en", false)
		if err := cat.Load(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Load = %v, want %q", err, want)
		}
		if got := cat.T("en", "main.a"); got != "[main.a]" {
			t.Errorf("T after a failed Load = %q", got)
		}
	}
	if err := New(filepath.Join(t.TempDir(), "none"), "en", false).Load(); err != nil {
		t.Errorf("missing dir = %v", err)
	}
}

// With reload a changed file is read again and a broken one has no keys until it is fixed; without
// reload the files read once stay, and a file added later is not read.
func TestReload(t *testing.T) {
	dir := writeFiles(t, map[string]string{"auth/en.txt": "title Sign in\n"})
	cat := New(dir, "en", true)
	step := func(name, want string) {
		t.Helper()
		if got := cat.T("en", "auth.title"); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	step("first read", "Sign in")
	writeFile(t, dir, "auth/en.txt", "title Log in\n", time.Now().Add(time.Hour))
	step("after an edit", "Log in")
	writeFile(t, dir, "auth/en.yaml", "title: Enter\n", time.Now().Add(time.Hour))
	step("both formats", "[auth.title]")
	if err := os.Remove(filepath.Join(dir, "auth/en.txt")); err != nil {
		t.Fatal(err)
	}
	step("switched to yaml", "Enter")
	writeFile(t, dir, "auth/en.yaml", "title: [\n", time.Now().Add(2*time.Hour))
	step("broken yaml", "[auth.title]")
	writeFile(t, dir, "auth/en.yaml", "title: Fixed\n", time.Now().Add(3*time.Hour))
	step("fixed yaml", "Fixed")

	boot := New(dir, "en", false)
	if got := boot.T("en", "auth.title"); got != "Fixed" {
		t.Fatalf("boot read = %q", got)
	}
	writeFile(t, dir, "auth/en.yaml", "title: Changed\n", time.Now().Add(4*time.Hour))
	writeFile(t, dir, "auth/hr.txt", "title Prijava\n", time.Now().Add(4*time.Hour))
	if got := boot.T("en", "auth.title"); got != "Fixed" {
		t.Errorf("reread without reload: %q", got)
	}
	if got := boot.T("hr", "auth.title"); got != "Fixed" {
		t.Errorf("read hr.txt after Load: %q", got)
	}
}
