// Package cachetest checks a cache.Store against the rules of the interface: run Store from the
// tests of every implementation, lux's and an app's own.
package cachetest

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dux/lux-go/lux/cache"
)

// Store runs the checks, each on a fresh empty store from newStore.
func Store(t *testing.T, newStore func(t *testing.T) cache.Store) {
	ctx := context.Background()
	run := func(name string, check func(t *testing.T, s cache.Store)) {
		t.Run(name, func(t *testing.T) { check(t, newStore(t)) })
	}

	run("missing keys are no error", func(t *testing.T, s cache.Store) {
		if val, ok, err := s.Get(ctx, "nope"); ok || err != nil || val != nil {
			t.Fatalf("Get = %q %v %v", val, ok, err)
		}
		for _, keys := range [][]string{nil, {}, {"a", "b"}} {
			if got, err := s.GetMulti(ctx, keys); err != nil || got == nil || len(got) != 0 {
				t.Fatalf("GetMulti(%q) = %v %v, want an empty map", keys, got, err)
			}
		}
		if err := s.Delete(ctx, "nope"); err != nil {
			t.Fatalf("Delete missing = %v", err)
		}
		if err := s.Delete(ctx); err != nil {
			t.Fatalf("Delete no keys = %v", err)
		}
		if err := s.SetMulti(ctx, nil, time.Minute); err != nil {
			t.Fatalf("SetMulti nothing = %v", err)
		}
	})

	run("values and keys round-trip as given", func(t *testing.T, s cache.Store) {
		vals := map[string][]byte{
			"plain":                   []byte(`{"a":1}`),
			"empty value":             {},
			"binary":                  {0, '\n', 0xff, ' ', '"'},
			"":                        []byte("empty key"),
			"a/b/../../c":             []byte("path-like key"),
			"line\nbreak \"quoted\"":  []byte("odd key"),
			"glob*?[x]\\":             []byte("glob key"),
			"ključ 键":                 []byte("unicode key"),
			strings.Repeat("k", 2000): []byte("long key"),
		}
		for key, val := range vals {
			if err := s.Set(ctx, key, val, time.Minute); err != nil {
				t.Fatalf("Set %q = %v", key, err)
			}
		}
		for key, want := range vals {
			got, ok, err := s.Get(ctx, key)
			if err != nil || !ok || !bytes.Equal(got, want) {
				t.Errorf("Get %q = %q %v %v, want %q", key, got, ok, err, want)
			}
		}
	})

	run("Set replaces the value and the expiry", func(t *testing.T, s cache.Store) {
		mustSet(t, s, "k", "one", 50*time.Millisecond)
		mustSet(t, s, "k", "two", 0)
		time.Sleep(120 * time.Millisecond)
		if got, ok, err := s.Get(ctx, "k"); err != nil || !ok || string(got) != "two" {
			t.Fatalf("Get after replace = %q %v %v, want two without expiry", got, ok, err)
		}
	})

	run("expired keys are missing", func(t *testing.T, s cache.Store) {
		mustSet(t, s, "short", "x", 50*time.Millisecond)
		if err := s.SetMulti(ctx, map[string][]byte{"m1": []byte("1"), "m2": []byte("2")}, 50*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		mustSet(t, s, "long", "y", time.Minute)
		time.Sleep(120 * time.Millisecond)
		if _, ok, err := s.Get(ctx, "short"); ok || err != nil {
			t.Fatalf("Get expired = %v %v", ok, err)
		}
		got, err := s.GetMulti(ctx, []string{"short", "m1", "m2", "long"})
		if err != nil || len(got) != 1 || string(got["long"]) != "y" {
			t.Fatalf("GetMulti with expired keys = %q %v, want only long", got, err)
		}
	})

	run("GetMulti returns only the keys it found", func(t *testing.T, s cache.Store) {
		if err := s.SetMulti(ctx, map[string][]byte{"a": []byte("1"), "b": {}}, time.Minute); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetMulti(ctx, []string{"a", "missing", "b", "a"})
		if err != nil || len(got) != 2 || string(got["a"]) != "1" || got["b"] == nil || len(got["b"]) != 0 {
			t.Fatalf("GetMulti = %q %v", got, err)
		}
	})

	run("Delete and Clear", func(t *testing.T, s cache.Store) {
		for _, key := range []string{"a", "b", "c"} {
			mustSet(t, s, key, key, time.Minute)
		}
		if err := s.Delete(ctx, "a", "b", "missing"); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetMulti(ctx, []string{"a", "b", "c"})
		if err != nil || len(got) != 1 || got["c"] == nil {
			t.Fatalf("after Delete = %q %v, want only c", got, err)
		}
		if err := s.Clear(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.Get(ctx, "c"); ok || err != nil {
			t.Fatalf("Get after Clear = %v %v", ok, err)
		}
		mustSet(t, s, "after", "x", time.Minute)
		if _, ok, err := s.Get(ctx, "after"); !ok || err != nil {
			t.Fatalf("Set after Clear does not read back: %v %v", ok, err)
		}
	})
}

func mustSet(t *testing.T, s cache.Store, key, val string, ttl time.Duration) {
	t.Helper()
	if err := s.Set(context.Background(), key, []byte(val), ttl); err != nil {
		t.Fatalf("Set %q = %v", key, err)
	}
}
