package lux

import (
	"context"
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

// help and an unknown command answer before the app boots.
func TestRunCommandBeforeBoot(t *testing.T) {
	boot := func() (*App, error) { t.Fatal("booted"); return nil, nil }
	cmds := []Command{{Name: "sync", Summary: "pulls the readings once"}}
	var out strings.Builder
	if err := runCommand("help", nil, boot, cmds, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bin/app [serve]", "bin/app migrate", "bin/app seed", "bin/app sync", "pulls the readings once", "bin/app help"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help lacks %q:\n%s", want, out.String())
		}
	}
	if err := runCommand("sycn", nil, boot, cmds, &out); err == nil || !strings.Contains(err.Error(), `unknown command "sycn"`) {
		t.Errorf("unknown command: %v", err)
	}
	if err := runCommand("help", nil, boot, []Command{{Name: "migrate"}}, &out); err == nil {
		t.Error("a second migrate command was accepted")
	}
}
