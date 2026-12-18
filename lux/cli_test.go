package lux

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// OnMigrate steps run after the schema, on every migrate.
func TestMigrateRunsOnMigrateAfterSchema(t *testing.T) {
	runs := 0
	app := newApp(t, nil, func(app *App) {
		app.OnMigrate(func(ctx context.Context, app *App) error {
			runs++
			_, err := app.DB().NewSelect().Model((*Project)(nil)).Count(ctx)
			return err
		})
	})
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if runs != 2 {
		t.Errorf("OnMigrate ran %d times over two migrates", runs)
	}
}

func TestSeedRefusedInProduction(t *testing.T) {
	app := newApp(t, nil, nil)
	seeded := false
	app.OnSeed(func(context.Context, *App) error { seeded = true; return nil })
	app.Config.Env = "production"
	if err := app.Seed(context.Background()); err == nil || !strings.Contains(err.Error(), "refused in production") || seeded {
		t.Fatalf("seed in production: %v, seeded %v", err, seeded)
	}
	app.Config.Env = "test"
	if err := app.Seed(context.Background()); err != nil || !seeded {
		t.Fatalf("seed in test: %v, seeded %v", err, seeded)
	}
}

func noRun(context.Context, *App, Args) error { return nil }

// testCommands are an app's commands: one with options and a group with subcommands.
var testCommands = []Command{
	{Name: "sync", Summary: "pulls the readings once", Args: "[station]",
		Opts: []Opt{{Name: "since", Value: "DATE", Default: "today", Summary: "first day"}, {Name: "dry", Summary: "writes nothing"}},
		Run:  noRun},
	{Name: "rule", Summary: "crop rules", Sub: []Command{
		{Name: "lint", Summary: "checks a rule", Args: "[id]", Run: noRun},
		{Name: "run", Summary: "runs a rule on a field", Args: "<id>", Opts: []Opt{{Name: "field", Value: "REF", Required: true, Summary: "the field"}}, Run: noRun},
	}},
}

// writeScripts makes bin/app.d in a fresh working dir: two scripts and a file that is not one.
func writeScripts(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"build": 0o755, "test": 0o755, "README": 0o644} {
		body := "#!/bin/sh\n# " + name + " the app\nexit 0\n"
		if err := os.WriteFile(filepath.Join(scriptDir, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
}

// help, --help, a group and the errors answer before the app boots.
func TestRunCommandBeforeBoot(t *testing.T) {
	writeScripts(t)
	boot := func() (*App, error) { t.Fatal("booted"); return nil, nil }
	var out strings.Builder
	if err := runCommand("help", nil, boot, testCommands, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"  bin/app serve", "  bin/app seed", "  bin/app lux ", "\n    job <name> [json opts]", "\n    render [METHOD] PATH",
		"  bin/app sync [station] [--since DATE] [--dry]", "pulls the readings once",
		"  bin/app rule ", "\n    lint [id]", "\n    run <id> --field REF ", "bin/app help",
		"scripts (bin/app.d):", "bin/app build", "build the app", "bin/app test"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "README") {
		t.Errorf("help lists a file that is not executable:\n%s", out.String())
	}

	out.Reset()
	if err := runCommand("sync", []string{"--help"}, boot, testCommands, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"usage: bin/app sync [station] [--since DATE] [--dry]", "--since DATE", "first day (default today)", "--dry"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("sync --help lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := runCommand("rule", nil, boot, testCommands, &out); err != nil || !strings.Contains(out.String(), "usage: bin/app rule <command>") || !strings.Contains(out.String(), "\n  run <id> --field REF ") {
		t.Errorf("group help: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := runCommand("rule", []string{"run", "--help"}, boot, testCommands, &out); err != nil || !strings.Contains(out.String(), "the field (required)") {
		t.Errorf("--help of a command with a required option: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := runCommand("lux", []string{"profile", "--help"}, boot, testCommands, &out); err != nil || !strings.Contains(out.String(), "usage: bin/app lux profile [METHOD] PATH [JSON body] [--as EMAIL]") {
		t.Errorf("lux profile --help: %v\n%s", err, out.String())
	}

	for _, c := range []struct {
		name string
		args []string
		cmds []Command
		want string
	}{
		{"sycn", nil, testCommands, `unknown command "sycn"`},
		{"rule", []string{"lnt"}, testCommands, `unknown command "rule lnt"`},
		{"sync", []string{"--sicne", "x"}, testCommands, "unknown option --sicne"},
		{"rule", []string{"run", "7"}, testCommands, "--field is required\nusage: bin/app rule run <id> --field REF"},
		{"help", nil, []Command{{Name: "x", Run: noRun, Opts: []Opt{{Name: "dry", Required: true}}}}, "--dry is required, so it needs a Value"},
		{"help", nil, []Command{{Name: "x", Run: noRun, Opts: []Opt{{Name: "at", Value: "T", Default: "now", Required: true}}}}, "--at is required, so it needs a Value and no Default"},
		{"build", nil, testCommands, "run it as bin/app build"},
		{"help", nil, []Command{{Name: "migrate", Run: noRun}}, `command "migrate" is defined twice`},
		{"help", nil, []Command{{Name: "lux", Run: noRun}}, `command "lux" is defined twice`},
		{"lux", []string{"rendr"}, testCommands, `unknown command "lux rendr"`},
		{"help", nil, []Command{{Name: "test", Run: noRun}}, `command "test" is defined twice`},
		{"help", nil, []Command{{Name: "half"}}, `command "half" needs either Run or Sub`},
	} {
		if err := runCommand(c.name, c.args, boot, c.cmds, &out); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %v: %v, want %q", c.name, c.args, err, c.want)
		}
	}
}

// A subcommand runs on the booted app with its parsed arguments.
func TestRunSubcommand(t *testing.T) {
	t.Chdir(t.TempDir())
	var got Args
	cmds := []Command{{Name: "rule", Sub: []Command{{Name: "run", Opts: []Opt{{Name: "field", Value: "REF"}},
		Run: func(_ context.Context, _ *App, a Args) error { got = a; return nil }}}}}
	boot := func() (*App, error) { return newApp(t, nil, nil), nil }
	if err := runCommand("rule", []string{"run", "7", "--field=f1"}, boot, cmds, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got.Arg(0) != "7" || got.String("field") != "f1" {
		t.Errorf("args = %+v", got)
	}
}

func TestParseArgs(t *testing.T) {
	cmd := testCommands[0]
	a, help, err := parseArgs(cmd, "sync", []string{"north", "--dry", "--since", "2026-01-01", "--", "--raw"})
	if err != nil || help || a.Bool("dry") != true || a.String("since") != "2026-01-01" || !slices.Equal(a.Pos(), []string{"north", "--raw"}) {
		t.Errorf("parsed %+v help %v err %v", a, help, err)
	}
	if a, _, _ := parseArgs(cmd, "sync", nil); a.String("since") != "today" || a.Bool("dry") || a.Arg(0) != "" {
		t.Errorf("defaults %+v", a)
	}
	if a, _, _ := parseArgs(cmd, "sync", []string{"--since=x"}); a.String("since") != "x" {
		t.Errorf("--since=x gave %q", a.String("since"))
	}
	if _, help, _ := parseArgs(cmd, "sync", []string{"-h"}); !help {
		t.Error("-h is not help")
	}
	for _, raw := range [][]string{{"--dry=1"}, {"--since"}, {"--nope"}} {
		if _, _, err := parseArgs(cmd, "sync", raw); err == nil || !strings.Contains(err.Error(), "usage: bin/app sync") {
			t.Errorf("%v: %v", raw, err)
		}
	}
	if err := (Args{usage: "bin/app job <name>"}).Usage(); err.Error() != "usage: bin/app job <name>" {
		t.Errorf("usage = %v", err)
	}
}
