package lux

import (
	"context"
	"strings"
	"testing"

	"github.com/dux/lux-go/lux/internal/testdb"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type itemV1 struct {
	Record
	Title string `db:"title" lux:"unique"`
}

func (*itemV1) Export(*Export)         {}
func (*itemV1) Can(*Ctx, Action) error { return nil }

type itemV2 struct {
	Record
	Title string   `db:"title" lux:"unique"`
	Count int      `db:"count"`
	Tags  []string `db:"tags" lux:"index"`
	Note  *string  `db:"note"`
}

func (*itemV2) Export(*Export)         {}
func (*itemV2) Can(*Ctx, Action) error { return nil }

func columns(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT column_name, data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '-')
		FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'items'`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for rows.Next() {
		var name, desc string
		if err := rows.Scan(&name, &desc); err != nil {
			t.Fatal(err)
		}
		out[name] = desc
	}
	return out
}

func indexes(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT indexname, indexdef FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'items'`)
	if err != nil {
		t.Fatal(err)
	}
	defs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var v [2]string
		return v, r.Scan(&v[0], &v[1])
	})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, d := range defs {
		out[d[0]] = d[1]
	}
	return out
}

func TestMigrate(t *testing.T) {
	ctx := context.Background()
	cfg := &Config{}
	cfg.Cache.MaxMB = 1
	pool := testdb.Pool(t)

	v1 := NewWithPool(cfg, pool)
	Register[itemV1](v1, "item", "items")
	if err := v1.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cols := columns(t, pool)
	if len(cols) != 5 || cols["ref"] != "text NO -" || cols["title"] != "text NO ''::text" || cols["created_at"] != "timestamp with time zone NO now()" {
		t.Errorf("v1 columns = %v", cols)
	}
	if _, ok := indexes(t, pool)["items_title_key"]; !ok {
		t.Errorf("unique index missing: %v", indexes(t, pool))
	}
	if err := system(v1).Create(&itemV1{Title: "kept"}); err != nil {
		t.Fatal(err)
	}

	v2 := NewWithPool(cfg, pool)
	Register[itemV2](v2, "item", "items")
	for range 2 { // the second run is a no-op
		if err := v2.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	cols = columns(t, pool)
	for col, want := range map[string]string{
		"count": "bigint NO 0",
		"tags":  "ARRAY NO '{}'::text[]",
		"note":  "text YES -",
	} {
		if cols[col] != want {
			t.Errorf("column %s = %q, want %q", col, cols[col], want)
		}
	}
	if len(cols) != 8 {
		t.Errorf("columns = %v", cols)
	}
	if def := indexes(t, pool)["items_tags_idx"]; !strings.Contains(def, "USING gin") {
		t.Errorf("gin index = %q", def)
	}

	items, err := Select[itemV2](system(v2), "WHERE title = $1", "kept")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Count != 0 || items[0].Tags == nil || len(items[0].Tags) != 0 || items[0].Note != nil {
		t.Errorf("old row after migrate = %+v", items)
	}
	if err := system(v2).Create(&itemV2{Title: "kept"}); err == nil || err.Error() != "title is already taken" {
		t.Errorf("duplicate title err = %v", err)
	}
}
