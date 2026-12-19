package lux

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/uptrace/bun"
)

type itemV1 struct {
	bun.BaseModel `bun:"table:items"`
	Record
	Title string `bun:"title" lux:"unique"`
}

func (*itemV1) Short(*Ctx) (any, error) { return nil, nil }
func (*itemV1) Full(*Ctx) (any, error)  { return nil, nil }
func (*itemV1) Can(*Ctx, Action) error  { return nil }

type itemV2 struct {
	bun.BaseModel `bun:"table:items"`
	Record
	Title  string           `bun:"title" lux:"unique"`
	Count  int              `bun:"count"`
	Tags   []string         `bun:"tags,array" lux:"index"`
	Note   *string          `bun:"note"`
	Point  []float64        `bun:"point,array"`
	Blocks []map[string]any `bun:"blocks" lux:"index"`
}

func (*itemV2) Short(*Ctx) (any, error) { return nil, nil }
func (*itemV2) Full(*Ctx) (any, error)  { return nil, nil }
func (*itemV2) Can(*Ctx, Action) error  { return nil }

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
	pc := testPool(t)

	v1 := openApp(t, cfg, pc)
	pool := v1.pool
	Register[itemV1](v1, "item")
	if err := v1.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cols := columns(t, pool)
	if len(cols) != 6 || cols["ref"] != "text NO -" || cols["title"] != "text NO ''::text" || cols["created_at"] != "timestamp with time zone NO now()" || cols["updater_ref"] != "text NO ''::text" {
		t.Errorf("v1 columns = %v", cols)
	}
	if _, ok := indexes(t, pool)["items_title_key"]; !ok {
		t.Errorf("unique index missing: %v", indexes(t, pool))
	}
	if err := system(v1).Create(&itemV1{Title: "kept"}); err != nil {
		t.Fatal(err)
	}

	v2 := openApp(t, cfg, pc)
	Register[itemV2](v2, "item")
	for range 2 { // the second run is a no-op
		if err := v2.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	cols = columns(t, pool)
	for col, want := range map[string]string{
		"count":  "bigint NO 0",
		"tags":   "ARRAY NO '{}'::text[]",
		"note":   "text YES -",
		"point":  "ARRAY NO '{}'::double precision[]",
		"blocks": "jsonb NO '[]'::jsonb",
	} {
		if cols[col] != want {
			t.Errorf("column %s = %q, want %q", col, cols[col], want)
		}
	}
	if len(cols) != 11 {
		t.Errorf("columns = %v", cols)
	}
	for _, name := range []string{"items_tags_idx", "items_blocks_idx"} {
		if def := indexes(t, pool)[name]; !strings.Contains(def, "USING gin") {
			t.Errorf("gin index %s = %q", name, def)
		}
	}

	var items []*itemV2
	err := system(v2).DB().NewSelect().Model(&items).Where("title = ?", "kept").Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Count != 0 || items[0].Tags == nil || len(items[0].Tags) != 0 || items[0].Note != nil || items[0].Blocks == nil || len(items[0].Blocks) != 0 {
		t.Errorf("old row after migrate = %+v", items)
	}
	if err := system(v2).Create(&itemV2{Title: "kept"}); err == nil || err.Error() != "title is already taken" {
		t.Errorf("duplicate title err = %v", err)
	}
	put := &itemV2{Title: "placed", Point: []float64{45.81234, 15.97781}, Blocks: []map[string]any{{"kind": "hero", "n": 2}, {"kind": "text"}}}
	if err := system(v2).Create(put); err != nil {
		t.Fatal(err)
	}
	got, err := LoadOne[itemV2](system(v2), put.Ref)
	if err != nil || len(got.Point) != 2 || got.Point[0] != 45.81234 || got.Point[1] != 15.97781 {
		t.Errorf("point round trip = %+v, %v", got, err)
	}
	if want := []map[string]any{{"kind": "hero", "n": float64(2)}, {"kind": "text"}}; got == nil || !reflect.DeepEqual(got.Blocks, want) {
		t.Errorf("blocks round trip = %+v", got)
	}
	var kinds []string
	if err := system(v2).DB().NewSelect().Table("items").ColumnExpr("jsonb_array_elements(blocks)->>'kind'").Where("ref = ?", put.Ref).Scan(ctx, &kinds); err != nil || !reflect.DeepEqual(kinds, []string{"hero", "text"}) {
		t.Errorf("blocks as stored = %v, %v", kinds, err)
	}
}

type itemArrayJSON struct {
	bun.BaseModel `bun:"table:items"`
	Record
	Blocks []map[string]any `bun:"blocks,array"`
}

func (*itemArrayJSON) Short(*Ctx) (any, error) { return nil, nil }
func (*itemArrayJSON) Full(*Ctx) (any, error)  { return nil, nil }
func (*itemArrayJSON) Can(*Ctx, Action) error  { return nil }

// a list of objects is one jsonb value, never a Postgres array of jsonb
func TestJSONListRefusesArrayTag(t *testing.T) {
	cfg := &Config{}
	cfg.Cache.MaxMB = 1
	app := openApp(t, cfg, testPool(t))
	defer func() {
		if p := recover(); p == nil || !strings.Contains(fmt.Sprint(p), "is jsonb and takes no ,array") {
			t.Errorf("panic = %v", p)
		}
	}()
	Register[itemArrayJSON](app, "item")
}

type itemMember struct {
	bun.BaseModel `bun:"table:items"`
	Record
	UserRef  string `bun:"user_ref"`
	RealmRef string `bun:"realm_ref"`
	Role     string `bun:"role"`
}

func (*itemMember) Short(*Ctx) (any, error) { return nil, nil }
func (*itemMember) Full(*Ctx) (any, error)  { return nil, nil }
func (*itemMember) Can(*Ctx, Action) error  { return nil }
func (*itemMember) Indexes() []Index {
	return []Index{
		{Columns: []string{"user_ref", "realm_ref"}, Unique: true},
		{Columns: []string{"realm_ref", "role"}},
	}
}

func TestMigrateIndexes(t *testing.T) {
	cfg := &Config{}
	cfg.Cache.MaxMB = 1
	app := openApp(t, cfg, testPool(t))
	Register[itemMember](app, "item")
	for range 2 {
		if err := app.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	ix := indexes(t, app.pool)
	if def := ix["items_user_ref_realm_ref_key"]; !strings.Contains(def, "UNIQUE") || !strings.Contains(def, "(user_ref, realm_ref)") {
		t.Errorf("unique index = %q", def)
	}
	if def := ix["items_realm_ref_role_idx"]; strings.Contains(def, "UNIQUE") || !strings.Contains(def, "(realm_ref, role)") {
		t.Errorf("index = %q", def)
	}

	c := system(app)
	if err := c.Create(&itemMember{UserRef: "u1", RealmRef: "r1"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(&itemMember{UserRef: "u1", RealmRef: "r2"}); err != nil {
		t.Fatal(err)
	}
	err := c.Create(&itemMember{UserRef: "u1", RealmRef: "r1"})
	var e *Error
	if !errors.As(err, &e) || e.Fields["realm_ref"] != "is already taken" {
		t.Errorf("duplicate err = %v", err)
	}
}

type itemMemberV2 struct {
	bun.BaseModel `bun:"table:items"`
	Record
	UserRef  *string `bun:"user_ref"`
	RealmRef string  `bun:"realm_ref"`
	Role     *string `bun:"role"`
}

func (*itemMemberV2) Short(*Ctx) (any, error) { return nil, nil }
func (*itemMemberV2) Full(*Ctx) (any, error)  { return nil, nil }
func (*itemMemberV2) Can(*Ctx, Action) error  { return nil }
func (*itemMemberV2) Indexes() []Index        { return (*itemMember)(nil).Indexes() }

// A field that became a pointer makes its NOT NULL column nullable and drops the default lux gave
// it, so a nil value stores NULL and rows without one do not collide on a unique index; a default
// the app set itself stays.
func TestMigrateDropsNotNull(t *testing.T) {
	ctx := context.Background()
	cfg := &Config{}
	cfg.Cache.MaxMB = 1
	pc := testPool(t)
	v1 := openApp(t, cfg, pc)
	Register[itemMember](v1, "item")
	if err := v1.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := system(v1).Create(&itemMember{UserRef: "u1", RealmRef: "r1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := v1.pool.Exec(ctx, "ALTER TABLE items ALTER COLUMN role SET DEFAULT 'member'"); err != nil {
		t.Fatal(err)
	}

	v2 := openApp(t, cfg, pc)
	Register[itemMemberV2](v2, "item")
	for range 2 { // the second run is a no-op
		if err := v2.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	cols := columns(t, v1.pool)
	if cols["user_ref"] != "text YES -" || cols["role"] != "text YES 'member'::text" || cols["realm_ref"] != "text NO ''::text" {
		t.Errorf("columns = %v", cols)
	}
	c := system(v2)
	for range 2 {
		if err := c.Create(&itemMemberV2{RealmRef: "r1"}); err != nil {
			t.Fatal(err)
		}
	}
	nulls, err := c.DB().NewSelect().Model((*itemMemberV2)(nil)).Where("realm_ref = 'r1' AND user_ref IS NULL").Count(ctx)
	if err != nil || nulls != 2 {
		t.Errorf("rows with NULL user_ref = %d, %v", nulls, err)
	}
}

type providerLink struct {
	bun.BaseModel `bun:"table:items"`
	Record
	OrganizationRef      string `bun:"organization_ref"`
	ExternalIdentifier   string `bun:"external_identifier"`
	IdentityProviderName string `bun:"identity_provider_name"`
}

func (*providerLink) Short(*Ctx) (any, error) { return nil, nil }
func (*providerLink) Full(*Ctx) (any, error)  { return nil, nil }
func (*providerLink) Can(*Ctx, Action) error  { return nil }
func (*providerLink) Indexes() []Index {
	return []Index{{Columns: []string{"organization_ref", "external_identifier", "identity_provider_name"}, Unique: true}}
}

// Postgres cuts names to 63 bytes, so a long index name is cut the same way, and a duplicate
// on it is still a field error.
func TestMigrateLongIndexName(t *testing.T) {
	cfg := &Config{}
	cfg.Cache.MaxMB = 1
	app := openApp(t, cfg, testPool(t))
	Register[providerLink](app, "provider_link")
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	name := "items_organization_ref_external_identifier_identity_provider_na"
	if def := indexes(t, app.pool)[name]; !strings.Contains(def, "UNIQUE") {
		t.Errorf("index %s = %q, have %v", name, def, indexes(t, app.pool))
	}

	c := system(app)
	if err := c.Create(&providerLink{OrganizationRef: "o1", ExternalIdentifier: "x1", IdentityProviderName: "saml"}); err != nil {
		t.Fatal(err)
	}
	err := c.Create(&providerLink{OrganizationRef: "o1", ExternalIdentifier: "x1", IdentityProviderName: "saml"})
	var e *Error
	if !errors.As(err, &e) || e.Fields["identity_provider_name"] != "is already taken" {
		t.Errorf("duplicate err = %v", err)
	}
}

type badIndex struct {
	bun.BaseModel `bun:"table:bad"`
	Record
}

func (*badIndex) Short(*Ctx) (any, error) { return nil, nil }
func (*badIndex) Full(*Ctx) (any, error)  { return nil, nil }
func (*badIndex) Can(*Ctx, Action) error  { return nil }
func (*badIndex) Indexes() []Index        { return []Index{{Columns: []string{"nope"}}} }

func TestIndexesUnknownColumnPanics(t *testing.T) {
	cfg := &Config{}
	cfg.Cache.MaxMB = 1
	app := openApp(t, cfg, testPool(t))
	defer func() {
		if p := recover(); p == nil || !strings.Contains(fmt.Sprint(p), `no column "nope"`) {
			t.Errorf("panic = %v", p)
		}
	}()
	Register[badIndex](app, "bad")
}
