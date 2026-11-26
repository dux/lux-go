// Package luxtest is the test harness of a lux app: a throwaway Postgres schema per test and a
// browser-like HTTP client. It does not import lux, so lux's own tests use it too.
package luxtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool returns a pool config for the database at url, bound to a fresh schema t_<hex> that is
// dropped on test cleanup. Callers may adjust it (MaxConns, a tracer) before lux builds the pool
// from it (lux.NewWithPoolConfig).
func Pool(t *testing.T, url string) *pgxpool.Config {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatalf("luxtest: parse %q: %v", url, err)
	}
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	schema := "t_" + hex.EncodeToString(buf)

	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatalf("luxtest: connect %q: %v (bin/test creates the database)", url, err)
	}
	defer conn.Close(ctx)
	ident := pgx.Identifier{schema}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatalf("luxtest: create schema: %v", err)
	}
	t.Cleanup(func() {
		conn, err := pgx.ConnectConfig(context.Background(), cfg.ConnConfig.Copy())
		if err != nil {
			t.Errorf("luxtest: cleanup connect: %v", err)
			return
		}
		defer conn.Close(context.Background())
		if _, err := conn.Exec(context.Background(), "DROP SCHEMA "+ident+" CASCADE"); err != nil {
			t.Errorf("luxtest: drop schema: %v", err)
		}
	})
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	return cfg
}
