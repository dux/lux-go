package lux

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/uptrace/bun"
)

type MigTodo struct {
	bun.BaseModel `bun:"table:mig_todos"`
	Record
	Name string `bun:"name"`
}

func (*MigTodo) Can(*Ctx, Action) error    { return nil }
func (t *MigTodo) Short(*Ctx) (any, error) { return t.Name, nil }
func (t *MigTodo) Full(*Ctx) (any, error)  { return t.Name, nil }

func migSQL(t *testing.T, app *App, sql string) {
	t.Helper()
	if _, err := app.pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func migType(t *testing.T, app *App, table, col string) string {
	t.Helper()
	var typ string
	err := app.pool.QueryRow(context.Background(), `SELECT coalesce((SELECT format_type(atttypid, atttypmod) FROM pg_attribute
		WHERE attrelid = to_regclass($1) AND attname = $2 AND attnum > 0 AND NOT attisdropped), '')`, table, col).Scan(&typ)
	if err != nil {
		t.Fatal(err)
	}
	return typ
}

func migApp(t *testing.T, setup string, ms ...Migration) *App {
	t.Helper()
	return newApp(t, nil, func(app *App) {
		Register[MigTodo](app, "mig_todo")
		if setup != "" {
			migSQL(t, app, setup)
		}
		app.Migrations(ms...)
	})
}

func TestMigrationRenameColumnRunsOnce(t *testing.T) {
	runs := 0
	app := migApp(t, "CREATE TABLE mig_todos (ref text, title text); INSERT INTO mig_todos VALUES ('r1', 'buy milk')",
		Migration{Name: "20261211_rename_title", Run: func(m *Migrator) error {
			runs++
			return m.RenameColumn("mig_todos", "title", "name")
		}})
	var name string
	if err := app.pool.QueryRow(context.Background(), "SELECT name FROM mig_todos").Scan(&name); err != nil || name != "buy milk" {
		t.Fatalf("name = %q, %v", name, err)
	}
	if migType(t, app, "mig_todos", "title") != "" {
		t.Fatal("title still exists")
	}
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if runs != 2 {
		t.Fatalf("runs = %d, want 2 (every migrate)", runs)
	}
	if err := app.pool.QueryRow(context.Background(), "SELECT name FROM mig_todos").Scan(&name); err != nil || name != "buy milk" {
		t.Fatalf("name = %q, %v", name, err)
	}
}

func TestMigrationRenameColumnFreshDatabase(t *testing.T) {
	app := migApp(t, "", Migration{Name: "20261211_rename_title", Run: func(m *Migrator) error {
		return m.RenameColumn("mig_todos", "title", "name")
	}})
	if migType(t, app, "mig_todos", "name") != "text" {
		t.Fatal("auto-migrate did not create name")
	}
}

// migBare is an app with only MigTodo, not yet migrated, after setup SQL ran.
func migBare(t *testing.T, setup string, ms ...Migration) *App {
	t.Helper()
	t.Setenv("LUX_ENV", "test")
	for _, key := range []string{"SECRET", "PORT", "DB_URL"} {
		t.Setenv(key, "")
	}
	var cfg Config
	if err := LoadConfig(&cfg, writeConfig(t, appYAML)); err != nil {
		t.Fatal(err)
	}
	app := openApp(t, &cfg, testPool(t))
	Register[MigTodo](app, "mig_todo")
	if setup != "" {
		migSQL(t, app, setup)
	}
	app.Migrations(ms...)
	return app
}

func TestMigrationRenameColumnErrors(t *testing.T) {
	rename := Migration{Name: "20261211_rename_title", Run: func(m *Migrator) error {
		return m.RenameColumn("mig_todos", "title", "name")
	}}
	for name, setup := range map[string]string{
		"both":    "CREATE TABLE mig_todos (title text, name text)",
		"neither": "CREATE TABLE mig_todos (other text)",
	} {
		t.Run(name, func(t *testing.T) {
			err := migBare(t, setup, rename).Migrate(context.Background())
			if err == nil || !strings.Contains(err.Error(), "lux: migration 20261211_rename_title: ") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestMigrationChangeType(t *testing.T) {
	var steps []Migration
	add := func(name, typ, using string) {
		steps = append(steps, Migration{Name: name, Run: func(m *Migrator) error {
			return m.ChangeType("mig_todos", "name", typ, using)
		}})
	}
	add("20261211_a_text_to_int", "integer", "name::integer")
	app := migApp(t, "CREATE TABLE mig_todos (ref text, name text); INSERT INTO mig_todos VALUES ('r1', '42')", steps...)
	if got := migType(t, app, "mig_todos", "name"); got != "integer" {
		t.Fatalf("type = %s", got)
	}
	// again with the same type: no-op, the column stays as is
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := app.pool.QueryRow(context.Background(), "SELECT name FROM mig_todos").Scan(&n); err != nil || n != 42 {
		t.Fatalf("n = %d, %v", n, err)
	}
}

func TestMigrationChangeTypmod(t *testing.T) {
	app := migBare(t, "CREATE TABLE mig_todos (name varchar(50))",
		Migration{Name: "20261211_a_widen", Run: func(m *Migrator) error {
			if err := m.ChangeType("mig_todos", "name", "varchar(100)", ""); err != nil {
				return err
			}
			// a second call in the same migration reuses the probe
			return m.ChangeType("mig_todos", "name", "varchar(100)", "")
		}})
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := migType(t, app, "mig_todos", "name"); got != "character varying(100)" {
		t.Fatalf("type = %s", got)
	}
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationChangeTypeMissing(t *testing.T) {
	app := migBare(t, "", Migration{Name: "20261211_a_missing", Run: func(m *Migrator) error {
		if err := m.ChangeType("nope", "name", "integer", ""); err != nil {
			return err
		}
		return m.ChangeType("lux_kv", "nope", "integer", "")
	}})
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationDropColumn(t *testing.T) {
	app := migApp(t, "CREATE TABLE mig_todos (name text, old text)",
		Migration{Name: "20261211_drop_old", Run: func(m *Migrator) error {
			return m.DropColumn("mig_todos", "old")
		}})
	if migType(t, app, "mig_todos", "old") != "" {
		t.Fatal("old still exists")
	}
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationRenameAndDropTable(t *testing.T) {
	app := migBare(t, "CREATE TABLE mig_old (x text); CREATE TABLE mig_gone (x text)",
		Migration{Name: "20261211_a_rename", Run: func(m *Migrator) error {
			if err := m.RenameTable("mig_old", "mig_new"); err != nil {
				return err
			}
			return m.DropTable("mig_gone")
		}})
	for range 2 {
		if err := app.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	var oldT, newT, goneT bool
	err := app.pool.QueryRow(ctx, "SELECT to_regclass('mig_old') IS NOT NULL, to_regclass('mig_new') IS NOT NULL, to_regclass('mig_gone') IS NOT NULL").Scan(&oldT, &newT, &goneT)
	if err != nil || oldT || !newT || goneT {
		t.Fatalf("old=%v new=%v gone=%v err=%v", oldT, newT, goneT, err)
	}
}

func TestMigrationRenameTableBoth(t *testing.T) {
	app := migBare(t, "CREATE TABLE mig_old (x text); CREATE TABLE mig_new (x text)",
		Migration{Name: "20261211_a_rename", Run: func(m *Migrator) error { return m.RenameTable("mig_old", "mig_new") }})
	if err := app.Migrate(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

func TestMigrationRollsBack(t *testing.T) {
	boom := errors.New("boom")
	app := migBare(t, "CREATE TABLE mig_todos (title text, extra text)",
		Migration{Name: "20261211_a_fails", Run: func(m *Migrator) error {
			if err := m.RenameColumn("mig_todos", "title", "name"); err != nil {
				return err
			}
			if err := m.Exec("ALTER TABLE mig_todos DROP COLUMN extra"); err != nil {
				return err
			}
			return boom
		}})
	err := app.Migrate(context.Background())
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "lux: migration 20261211_a_fails: ") {
		t.Fatalf("err = %v", err)
	}
	if migType(t, app, "mig_todos", "title") == "" || migType(t, app, "mig_todos", "extra") == "" {
		t.Fatal("earlier statements were not rolled back")
	}
}

func TestMigrationOrder(t *testing.T) {
	var got []string
	run := func(name string) Migration {
		return Migration{Name: name, Run: func(*Migrator) error { got = append(got, name); return nil }}
	}
	migApp(t, "", run("20261212_b"), run("20261101_a"), run("20261211_c"))
	if strings.Join(got, ",") != "20261101_a,20261211_c,20261212_b" {
		t.Fatalf("order = %v", got)
	}
}

func TestMigrationRegisterPanics(t *testing.T) {
	ok := func(*Migrator) error { return nil }
	app := migBare(t, "", Migration{Name: "20261211_x", Run: ok})
	for name, m := range map[string]Migration{
		"no date":    {Name: "rename_title", Run: ok},
		"date last":  {Name: "rename_title_20261211", Run: ok},
		"uppercase":  {Name: "20261211_Rename", Run: ok},
		"no what":    {Name: "20261211", Run: ok},
		"nil run":    {Name: "20261211_y"},
		"duplicate":  {Name: "20261211_x", Run: ok},
		"short date": {Name: "261211_x", Run: ok},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("want panic")
				}
			}()
			app.Migrations(m)
		})
	}
}
