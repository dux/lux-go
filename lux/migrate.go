package lux

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// migrate creates the table, adds missing columns and creates indexes (tags and Indexes). It never
// drops columns or changes types; a column the model lacks is only logged. A NOT NULL column whose
// field became a pointer drops NOT NULL, and the default lux gave it as a non-pointer (so nil
// stores NULL); a default of the app's own choosing stays.
func migrate(ctx context.Context, pool *pgxpool.Pool, s *schema) error {
	table := pgx.Identifier{s.table}.Sanitize()
	defs := make([]string, len(s.fields))
	for i := range s.fields {
		defs[i] = columnDef(&s.fields[i])
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (%s)", table, strings.Join(defs, ", "))); err != nil {
		return err
	}

	rows, err := pool.Query(ctx, "SELECT column_name, is_nullable = 'YES', coalesce(column_default, '') FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1", s.table)
	if err != nil {
		return err
	}
	existing, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (column, error) {
		var col column
		return col, r.Scan(&col.name, &col.nullable, &col.def)
	})
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, col := range existing {
		have[col.name] = true
		f, ok := s.byColumn[col.name]
		if !ok {
			slog.Warn("lux: column not in model", "table", s.table, "column", col.name)
			continue
		}
		if !f.notNull && !col.nullable {
			slog.Info("lux: drop not null", "table", s.table, "column", col.name)
			name := pgx.Identifier{col.name}.Sanitize()
			alter := "DROP NOT NULL"
			if d := sqlTypes[f.goType.Elem()][1]; col.def == d || strings.HasPrefix(col.def, d+"::") {
				alter += ", ALTER COLUMN " + name + " DROP DEFAULT"
			}
			if _, err := pool.Exec(ctx, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s %s", table, name, alter)); err != nil {
				return err
			}
		}
	}
	for i := range s.fields {
		f := &s.fields[i]
		if have[f.column] {
			continue
		}
		slog.Info("lux: add column", "table", s.table, "column", f.column)
		if _, err := pool.Exec(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", table, columnDef(f))); err != nil {
			return err
		}
	}

	for i := range s.fields {
		f := &s.fields[i]
		col := pgx.Identifier{f.column}.Sanitize()
		if f.unique {
			name := pgx.Identifier{Index{Columns: []string{f.column}, Unique: true}.name(s.table)}.Sanitize()
			if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE UNIQUE INDEX IF NOT EXISTS %s ON %s (%s)", name, table, col)); err != nil {
				return err
			}
		}
		if f.indexed {
			name := pgx.Identifier{Index{Columns: []string{f.column}}.name(s.table)}.Sanitize()
			using := ""
			if f.sqlType == "text[]" || f.sqlType == "jsonb" {
				using = " USING gin"
			}
			if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s%s (%s)", name, table, using, col)); err != nil {
				return err
			}
		}
	}
	for _, ix := range s.indexes {
		cols := make([]string, len(ix.Columns))
		for i, col := range ix.Columns {
			cols[i] = pgx.Identifier{col}.Sanitize()
		}
		unique := ""
		if ix.Unique {
			unique = "UNIQUE "
		}
		name := pgx.Identifier{ix.name(s.table)}.Sanitize()
		if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE %sINDEX IF NOT EXISTS %s ON %s (%s)", unique, name, table, strings.Join(cols, ", "))); err != nil {
			return err
		}
	}
	return nil
}

// column is an existing column of a migrated table.
type column struct {
	name     string
	nullable bool
	def      string // column_default, "" for none
}

func columnDef(f *field) string {
	def := pgx.Identifier{f.column}.Sanitize() + " " + f.sqlType
	switch {
	case f.column == "ref":
		def += " PRIMARY KEY"
	case f.notNull:
		def += " NOT NULL DEFAULT " + f.def
	}
	return def
}
