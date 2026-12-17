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
	if err := checkTypes(ctx, pool, s, have); err != nil {
		return err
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
			if strings.HasSuffix(f.sqlType, "[]") || f.sqlType == "jsonb" {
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

// checkTypes logs each existing column whose type differs from the explicit type of its field
// (bun:",type:..."); migrate never retypes a column, that is a dated Migration.
func checkTypes(ctx context.Context, pool *pgxpool.Pool, s *schema, have map[string]bool) error {
	want := map[string]string{}
	for i := range s.fields {
		if f := &s.fields[i]; f.explicitType && have[f.column] {
			want[f.column] = f.sqlType
		}
	}
	if len(want) == 0 {
		return nil
	}
	rows, err := pool.Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
		WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.' || quote_ident($1)) AND a.attnum > 0 AND NOT a.attisdropped`, s.table)
	if err != nil {
		return err
	}
	types, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var v [2]string
		return v, r.Scan(&v[0], &v[1])
	})
	if err != nil {
		return err
	}
	for _, t := range types {
		if w, ok := want[t[0]]; ok && canonicalType(w) != t[1] {
			slog.Warn("lux: column type differs from the model", "table", s.table, "column", t[0], "column_type", t[1], "model_type", w)
		}
	}
	return nil
}

// canonicalType spells a type the way Postgres' format_type does: "varchar(20)" is
// "character varying(20)", "decimal(8, 2)" is "numeric(8,2)".
func canonicalType(t string) string {
	t = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(t)), " ", "")
	name, rest, _ := strings.Cut(t, "(")
	array := strings.HasSuffix(t, "[]")
	if rest == "" {
		name = strings.TrimSuffix(name, "[]")
	} else {
		rest = "(" + strings.TrimSuffix(rest, "[]")
	}
	if alias, ok := typeAliases[name]; ok {
		name = alias
	}
	if array {
		rest += "[]"
	}
	return name + rest
}

var typeAliases = map[string]string{
	"varchar": "character varying", "charactervarying": "character varying", "char": "character",
	"int": "integer", "int4": "integer", "int8": "bigint", "int2": "smallint", "decimal": "numeric",
	"float8": "double precision", "doubleprecision": "double precision", "float4": "real", "bool": "boolean",
	"timestamp": "timestamp without time zone", "timestamptz": "timestamp with time zone",
	"timestampwithouttimezone": "timestamp without time zone", "timestampwithtimezone": "timestamp with time zone",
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
