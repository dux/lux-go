package lux

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// KV is a key-value store with expiry shared by every process, on the unlogged table lux_kv that
// Migrate creates: login codes, single-use nonces, throttle counters. Expired keys read as absent
// and every 100th Set or Incr deletes them. Expiry follows the app's clock (App.Now). Calls run on
// their own connection, never inside lux.Tx; a Postgres crash empties the table.
//
//	err := app.KV().Set(ctx, "code:"+email, []byte(code), 10*time.Minute)
//	v, ok, err := app.KV().Take(ctx, "code:"+email) // single use
type KV struct {
	pool   *pgxpool.Pool
	now    func() time.Time // App.Now
	writes atomic.Uint64
}

// KV is the app's shared key-value store.
func (a *App) KV() *KV { return a.kv }

const kvSweepEvery = 100

func migrateKV(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, "CREATE UNLOGGED TABLE IF NOT EXISTS lux_kv (key text PRIMARY KEY, value bytea NOT NULL, expires_at timestamptz NOT NULL)")
	return err
}

// Get returns key's value; ok is false when it is absent or expired.
func (k *KV) Get(ctx context.Context, key string) (value []byte, ok bool, err error) {
	err = k.pool.QueryRow(ctx, "SELECT value FROM lux_kv WHERE key = $1 AND expires_at > $2", key, k.now()).Scan(&value)
	return scanned(value, err)
}

// Set stores value under key for ttl, replacing any value and expiry it had.
func (k *KV) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if value == nil {
		value = []byte{} // pgx sends nil as NULL
	}
	_, err := k.pool.Exec(ctx, `INSERT INTO lux_kv (key, value, expires_at) VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at`, key, value, k.now().Add(ttl))
	if err != nil {
		return err
	}
	k.sweep(ctx)
	return nil
}

// Take returns key's value and deletes it in one statement, so of concurrent callers only one
// gets it; ok is false when it is absent or expired.
func (k *KV) Take(ctx context.Context, key string) (value []byte, ok bool, err error) {
	var live bool
	err = k.pool.QueryRow(ctx, "DELETE FROM lux_kv WHERE key = $1 RETURNING value, expires_at > $2", key, k.now()).Scan(&value, &live)
	if err == nil && !live {
		return nil, false, nil
	}
	return scanned(value, err)
}

// Incr adds 1 to the counter under key and returns the new count. A missing or expired key starts
// at 1 and expires after ttl; incrementing keeps that expiry, so ttl is a fixed window. The value
// is the count in decimal, as Get returns it.
func (k *KV) Incr(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	return k.IncrBy(ctx, key, 1, ttl)
}

// IncrBy is Incr adding n: a missing or expired key starts at n, so a total such as bytes per
// window is one statement too.
func (k *KV) IncrBy(ctx context.Context, key string, n int64, ttl time.Duration) (int64, error) {
	total, _, err := k.IncrUntil(ctx, key, n, ttl)
	return total, err
}

// IncrUntil is IncrBy also returning when the window ends, e.g. for a "try again in" answer.
func (k *KV) IncrUntil(ctx context.Context, key string, n int64, ttl time.Duration) (total int64, until time.Time, err error) {
	now := k.now()
	err = k.pool.QueryRow(ctx, `INSERT INTO lux_kv AS kv (key, value, expires_at) VALUES ($1, convert_to($3::bigint::text, 'UTF8'), $2)
		ON CONFLICT (key) DO UPDATE SET
			value = CASE WHEN kv.expires_at > $4 THEN convert_to((convert_from(kv.value, 'UTF8')::bigint + $3::bigint)::text, 'UTF8') ELSE excluded.value END,
			expires_at = CASE WHEN kv.expires_at > $4 THEN kv.expires_at ELSE excluded.expires_at END
		RETURNING convert_from(value, 'UTF8')::bigint, expires_at`, key, now.Add(ttl), n, now).Scan(&total, &until)
	if err != nil {
		return 0, time.Time{}, err
	}
	k.sweep(ctx)
	return total, until, nil
}

// Delete removes key; a missing key is no error.
func (k *KV) Delete(ctx context.Context, key string) error {
	_, err := k.pool.Exec(ctx, "DELETE FROM lux_kv WHERE key = $1", key)
	return err
}

// sweep deletes the expired keys on every kvSweepEvery-th write of this process; the write it
// follows succeeded, so a failure is only logged.
func (k *KV) sweep(ctx context.Context) {
	if k.writes.Add(1)%kvSweepEvery != 0 {
		return
	}
	if _, err := k.pool.Exec(ctx, "DELETE FROM lux_kv WHERE expires_at <= $1", k.now()); err != nil {
		slog.Warn("lux: kv sweep", "err", err)
	}
}

// scanned maps a single-row scan to (value, ok, err): no row is absent, not an error.
func scanned(value []byte, err error) ([]byte, bool, error) {
	if IsNoRows(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return value, true, nil
}
