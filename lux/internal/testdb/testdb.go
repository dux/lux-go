// Package testdb gives each test its own throwaway Postgres schema.
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultURL = "postgres:///lux_go_test?host=/tmp"

// Config returns a pool config bound to a fresh schema t_<hex>, dropped on test cleanup.
// Callers may adjust it (for example set a tracer) before calling Open.
func Config(t *testing.T) *pgxpool.Config {
	t.Helper()
	url := os.Getenv("LUX_TEST_DB")
	if url == "" {
		url = defaultURL
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatalf("testdb: parse %q: %v", url, err)
	}
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	schema := "t_" + hex.EncodeToString(buf)

	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatalf("testdb: connect %q: %v (run: make testdb)", url, err)
	}
	defer conn.Close(ctx)
	ident := pgx.Identifier{schema}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatalf("testdb: create schema: %v", err)
	}
	t.Cleanup(func() {
		conn, err := pgx.ConnectConfig(context.Background(), cfg.ConnConfig.Copy())
		if err != nil {
			t.Errorf("testdb: cleanup connect: %v", err)
			return
		}
		defer conn.Close(context.Background())
		if _, err := conn.Exec(context.Background(), "DROP SCHEMA "+ident+" CASCADE"); err != nil {
			t.Errorf("testdb: drop schema: %v", err)
		}
	})
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	return cfg
}

// Open builds a pool from cfg and closes it on test cleanup (before the schema is dropped).
func Open(t *testing.T, cfg *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("testdb: pool: %v (run: make testdb)", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("testdb: ping: %v (run: make testdb)", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Pool returns a pool whose search_path is a fresh schema.
func Pool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return Open(t, Config(t))
}
