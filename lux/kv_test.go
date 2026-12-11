package lux

import (
	"context"
	"sync"
	"testing"
	"time"
)

// expire moves key's expiry into the past, as if its ttl ran out.
func expire(t *testing.T, app *App, key string) {
	t.Helper()
	if _, err := app.pool.Exec(context.Background(), "UPDATE lux_kv SET expires_at = now() - interval '1 second' WHERE key = $1", key); err != nil {
		t.Fatal(err)
	}
}

func TestKVSetGetExpiry(t *testing.T) {
	app := newApp(t, nil, nil)
	kv, ctx := app.KV(), context.Background()
	if _, ok, err := kv.Get(ctx, "a"); ok || err != nil {
		t.Errorf("missing key: ok %v, err %v", ok, err)
	}
	if err := kv.Set(ctx, "a", []byte("one"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := kv.Set(ctx, "a", []byte("two"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := kv.Get(ctx, "a"); !ok || err != nil || string(v) != "two" {
		t.Errorf("Get = %q %v %v", v, ok, err)
	}
	if err := kv.Set(ctx, "empty", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := kv.Get(ctx, "empty"); !ok || err != nil || len(v) != 0 {
		t.Errorf("Get empty = %q %v %v", v, ok, err)
	}

	expire(t, app, "a")
	if _, ok, err := kv.Get(ctx, "a"); ok || err != nil {
		t.Errorf("expired Get: ok %v, err %v", ok, err)
	}
	if _, ok, err := kv.Take(ctx, "a"); ok || err != nil {
		t.Errorf("expired Take: ok %v, err %v", ok, err)
	}

	if err := kv.Delete(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := kv.Get(ctx, "empty"); ok {
		t.Error("deleted key still there")
	}
}

// Expired rows are deleted every kvSweepEvery writes.
func TestKVSweep(t *testing.T) {
	app := newApp(t, nil, nil)
	kv, ctx := app.KV(), context.Background()
	if err := kv.Set(ctx, "old", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	expire(t, app, "old")
	for range kvSweepEvery {
		if err := kv.Set(ctx, "new", []byte("x"), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := app.pool.QueryRow(ctx, "SELECT count(*) FROM lux_kv").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("rows after sweep = %d, want 1", n)
	}
}

// Of concurrent Takes of one key, exactly one gets the value.
func TestKVTakeSingleUse(t *testing.T) {
	app := newApp(t, nil, nil)
	kv, ctx := app.KV(), context.Background()
	for i := range 20 {
		if err := kv.Set(ctx, "nonce", []byte("v"), time.Hour); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var got [2]bool
		for j := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				v, ok, err := kv.Take(ctx, "nonce")
				if err != nil {
					t.Error(err)
				}
				got[j] = ok && string(v) == "v"
			}()
		}
		wg.Wait()
		if got[0] == got[1] {
			t.Fatalf("round %d: takes = %v, want exactly one", i, got)
		}
	}
	if _, ok, _ := kv.Get(ctx, "nonce"); ok {
		t.Error("taken key still there")
	}
}

// Incr counts within the ttl of the key's creation; once expired it starts over with a new ttl.
func TestKVIncr(t *testing.T) {
	app := newApp(t, nil, nil)
	kv, ctx := app.KV(), context.Background()
	expiry := func() time.Time {
		t.Helper()
		var at time.Time
		if err := app.pool.QueryRow(ctx, "SELECT expires_at FROM lux_kv WHERE key = 'hits'").Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	for want := int64(1); want <= 3; want++ {
		ttl := time.Hour
		if want > 1 {
			ttl = 24 * time.Hour // ignored: the key exists
		}
		n, err := kv.Incr(ctx, "hits", ttl)
		if err != nil || n != want {
			t.Fatalf("Incr = %d %v, want %d", n, err, want)
		}
	}
	if left := time.Until(expiry()); left > time.Hour || left < 59*time.Minute {
		t.Errorf("expiry in %v, want the first ttl (1h)", left)
	}
	if v, ok, _ := kv.Get(ctx, "hits"); !ok || string(v) != "3" {
		t.Errorf("Get = %q %v", v, ok)
	}

	expire(t, app, "hits")
	if n, err := kv.Incr(ctx, "hits", 2*time.Hour); err != nil || n != 1 {
		t.Errorf("Incr after expiry = %d %v, want 1", n, err)
	}
	if left := time.Until(expiry()); left < 119*time.Minute {
		t.Errorf("expiry after restart in %v, want 2h", left)
	}
}

func TestKVIncrBy(t *testing.T) {
	app := newApp(t, nil, nil)
	kv, ctx := app.KV(), context.Background()
	for _, step := range []struct{ n, want int64 }{{0, 0}, {700, 700}, {300, 1000}, {0, 1000}} {
		if total, err := kv.IncrBy(ctx, "bytes", step.n, time.Hour); err != nil || total != step.want {
			t.Fatalf("IncrBy(%d) = %d %v, want %d", step.n, total, err, step.want)
		}
	}
	if n, err := kv.Incr(ctx, "bytes", time.Hour); err != nil || n != 1001 {
		t.Errorf("Incr after IncrBy = %d %v, want 1001", n, err)
	}
	expire(t, app, "bytes")
	if total, err := kv.IncrBy(ctx, "bytes", 5, time.Hour); err != nil || total != 5 {
		t.Errorf("IncrBy after expiry = %d %v, want 5", total, err)
	}
}

// IncrUntil reports the window's end: set by the hit that opens it, kept by the next ones.
func TestKVIncrUntil(t *testing.T) {
	app := newApp(t, nil, nil)
	kv, ctx := app.KV(), context.Background()
	_, first, err := kv.IncrUntil(ctx, "window", 1, time.Hour)
	if err != nil || time.Until(first) > time.Hour || time.Until(first) < 59*time.Minute {
		t.Fatalf("first hit: until %v %v", first, err)
	}
	if n, until, err := kv.IncrUntil(ctx, "window", 1, 24*time.Hour); err != nil || n != 2 || !until.Equal(first) {
		t.Errorf("second hit = %d until %v %v, want 2 until %v", n, until, err, first)
	}
	expire(t, app, "window")
	if n, until, err := kv.IncrUntil(ctx, "window", 1, 2*time.Hour); err != nil || n != 1 || time.Until(until) < 119*time.Minute {
		t.Errorf("after expiry = %d until %v %v", n, until, err)
	}
}

// Expiry follows the app's clock, so a test moves time instead of sleeping.
func TestKVFollowsTheClock(t *testing.T) {
	app := newApp(t, nil, nil)
	kv, ctx := app.KV(), context.Background()
	at := time.Now()
	app.SetClock(func() time.Time { return at })
	if err := kv.Set(ctx, "k", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if wait, err := kv.Throttle(ctx, "t", 2, 1, time.Minute); err != nil || wait != time.Minute {
		t.Fatalf("throttle over the limit = %s, %v, want the whole minute", wait, err)
	}
	at = at.Add(2 * time.Minute)
	if _, ok, err := kv.Get(ctx, "k"); ok || err != nil {
		t.Errorf("a key past its ttl: ok %v, err %v", ok, err)
	}
	if wait, err := kv.Throttle(ctx, "t", 1, 1, time.Minute); err != nil || wait != 0 {
		t.Errorf("throttle in a new window = %s, %v, want 0", wait, err)
	}
}
