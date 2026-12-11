package lux

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Migration is a dated schema change auto-migrate cannot make (rename, drop, retype). Name is
// "YYYYMMDD_what", e.g. "20261211_rename_todo_title". Run goes through the Migrator helpers, which
// are no-ops once the change is done: every migration runs on every Migrate, nothing records which ran.
type Migration struct {
	Name string
	Run  func(m *Migrator) error
}

var migrationName = regexp.MustCompile(`^[0-9]{8}_[a-z0-9_]+$`)

// Migrations registers dated migrations; Migrate runs them in name order, each in its own
// transaction, after lux's own tables and before the models are auto-migrated. It panics on a bad
// name (date first, lowercase), a nil Run or a name registered twice.
func (a *App) Migrations(ms ...Migration) {
	a.mustNotStart()
	for _, m := range ms {
		if !migrationName.MatchString(m.Name) {
			panic(fmt.Sprintf("lux: migration name %q must look like 20261211_rename_todo_title", m.Name))
		}
		if m.Run == nil {
			panic(fmt.Sprintf("lux: migration %s has no Run", m.Name))
		}
		i, dup := slices.BinarySearchFunc(a.migrations, m.Name, func(x Migration, name string) int {
			return strings.Compare(x.Name, name)
		})
		if dup {
			panic(fmt.Sprintf("lux: migration %s registered twice", m.Name))
		}
		a.migrations = slices.Insert(a.migrations, i, m)
	}
}

// runMigrations runs every migration in name order, each in its own transaction.
func (a *App) runMigrations(ctx context.Context) error {
	for _, m := range a.migrations {
		if err := a.runMigration(ctx, m); err != nil {
			return fmt.Errorf("lux: migration %s: %w", m.Name, err)
		}
	}
	return nil
}

func (a *App) runMigration(ctx context.Context, m Migration) error {
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := m.Run(&Migrator{ctx: ctx, tx: tx, name: m.Name}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Migrator is a Migration's handle on its transaction and the current schema. Tables and columns
// are plain names, quoted for you.
type Migrator struct {
	ctx  context.Context
	tx   pgx.Tx
	name string
}

// Context is the Migrate context.
func (m *Migrator) Context() context.Context { return m.ctx }

func (m *Migrator) did(what string) {
	slog.Info("lux: migration", "name", m.name, "did", what)
}

// HasTable reports whether the table exists.
func (m *Migrator) HasTable(table string) (bool, error) {
	var ok bool
	err := m.tx.QueryRow(m.ctx, "SELECT to_regclass(quote_ident(current_schema()) || '.' || quote_ident($1)) IS NOT NULL", table).Scan(&ok)
	return ok, err
}

// HasColumn reports whether the table has the column.
func (m *Migrator) HasColumn(table, column string) (bool, error) {
	typ, err := m.ColumnType(table, column)
	return typ != "", err
}

// ColumnType is the column's type as Postgres prints it (format_type, e.g. "character varying(50)"),
// "" when the table or column is missing.
func (m *Migrator) ColumnType(table, column string) (string, error) {
	var typ string
	err := m.tx.QueryRow(m.ctx, `SELECT coalesce((SELECT format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
		WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.' || quote_ident($1))
		AND a.attname = $2 AND a.attnum > 0 AND NOT a.attisdropped), '')`, table, column).Scan(&typ)
	return typ, err
}

// RenameColumn renames a column. A missing table is a no-op (a fresh database: auto-migrate creates
// it in its new shape), so is a column already renamed. Both columns present, or neither, is an error.
func (m *Migrator) RenameColumn(table, from, to string) error {
	has, err := m.HasTable(table)
	if err != nil || !has {
		return err
	}
	hasFrom, err := m.HasColumn(table, from)
	if err != nil {
		return err
	}
	hasTo, err := m.HasColumn(table, to)
	if err != nil {
		return err
	}
	switch {
	case hasFrom && hasTo:
		return fmt.Errorf("rename %s.%s to %s: both columns exist (half done, merge them by hand)", table, from, to)
	case !hasFrom && !hasTo:
		return fmt.Errorf("rename %s.%s to %s: no such column", table, from, to)
	case hasTo:
		return nil
	}
	if _, err := m.tx.Exec(m.ctx, fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s",
		pgx.Identifier{table}.Sanitize(), pgx.Identifier{from}.Sanitize(), pgx.Identifier{to}.Sanitize())); err != nil {
		return err
	}
	m.did(fmt.Sprintf("renamed %s.%s to %s", table, from, to))
	return nil
}

// RenameTable renames a table. A missing from is a no-op (already renamed, or a fresh database);
// both tables present is an error.
func (m *Migrator) RenameTable(from, to string) error {
	hasFrom, err := m.HasTable(from)
	if err != nil || !hasFrom {
		return err
	}
	hasTo, err := m.HasTable(to)
	if err != nil {
		return err
	}
	if hasTo {
		return fmt.Errorf("rename table %s to %s: both tables exist (half done, merge them by hand)", from, to)
	}
	if _, err := m.tx.Exec(m.ctx, fmt.Sprintf("ALTER TABLE %s RENAME TO %s", pgx.Identifier{from}.Sanitize(), pgx.Identifier{to}.Sanitize())); err != nil {
		return err
	}
	m.did(fmt.Sprintf("renamed table %s to %s", from, to))
	return nil
}

// DropColumn drops a column; a missing table or column is a no-op.
func (m *Migrator) DropColumn(table, column string) error {
	has, err := m.HasColumn(table, column)
	if err != nil || !has {
		return err
	}
	if _, err := m.tx.Exec(m.ctx, fmt.Sprintf("ALTER TABLE %s DROP COLUMN IF EXISTS %s", pgx.Identifier{table}.Sanitize(), pgx.Identifier{column}.Sanitize())); err != nil {
		return err
	}
	m.did(fmt.Sprintf("dropped %s.%s", table, column))
	return nil
}

// DropTable drops a table; a missing table is a no-op.
func (m *Migrator) DropTable(table string) error {
	has, err := m.HasTable(table)
	if err != nil || !has {
		return err
	}
	if _, err := m.tx.Exec(m.ctx, "DROP TABLE IF EXISTS "+pgx.Identifier{table}.Sanitize()); err != nil {
		return err
	}
	m.did("dropped table " + table)
	return nil
}

// ChangeType retypes a column to typ (any Postgres type, e.g. "integer", "varchar(100)").
// using is the conversion expression for USING ("" for none), e.g. "title::integer".
// A missing table or column, or a column already of that type (typmod included), is a no-op.
func (m *Migrator) ChangeType(table, column, typ, using string) error {
	cur, err := m.ColumnType(table, column)
	if err != nil || cur == "" {
		return err
	}
	want, err := m.normalizeType(typ)
	if err != nil {
		return err
	}
	if cur == want {
		return nil
	}
	q := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s", pgx.Identifier{table}.Sanitize(), pgx.Identifier{column}.Sanitize(), typ)
	if using != "" {
		q += " USING " + using
	}
	if _, err := m.tx.Exec(m.ctx, q); err != nil {
		return err
	}
	m.did(fmt.Sprintf("changed %s.%s from %s to %s", table, column, cur, want))
	return nil
}

// normalizeType is how Postgres prints typ, found by creating a throwaway temp table.
func (m *Migrator) normalizeType(typ string) (string, error) {
	if _, err := m.tx.Exec(m.ctx, "CREATE TEMP TABLE lux_type_probe (x "+typ+") ON COMMIT DROP"); err != nil {
		return "", err
	}
	var want string
	err := m.tx.QueryRow(m.ctx, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute
		WHERE attrelid = 'pg_temp.lux_type_probe'::regclass AND attname = 'x'`).Scan(&want)
	if err != nil {
		return "", err
	}
	_, err = m.tx.Exec(m.ctx, "DROP TABLE pg_temp.lux_type_probe")
	return want, err
}

// Exec runs sql as is. It runs on every Migrate, so it must be safe to run again: use IF EXISTS
// and friends, or guard it with HasColumn.
func (m *Migrator) Exec(sql string, args ...any) error {
	_, err := m.tx.Exec(m.ctx, sql, args...)
	return err
}
