// Package cache is lux's caching. Cache is the typed cache an app reads and writes: Go values as
// JSON in any Store (Memory, Dir, Redis or the app's own), through Get, GetMulti, Set, SetMulti,
// Fetch and FetchMulti, plus Cache.Delete and Cache.Clear. LRU is the in-memory byte cache under
// lux's row and export cache and Memory; TTL a small map of live values for one process.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/sync/singleflight"
)

// Cache stores Go values as JSON in a Store.
//
// A key is a hit when it exists, whatever its value: a cached nil, false, 0, "" or empty slice
// is returned as such and never recomputed, so a "nothing found" answer can be cached too. Every
// read decodes a fresh value, so callers may change what they get. Types that do not round-trip
// through JSON (channels, funcs, unexported fields, any holding numbers that come back as
// float64) should not be cached; use concrete types.
//
// Fetch and FetchMulti treat the cache as an optimisation: a Store error while reading or writing
// is logged and the value is computed and returned anyway. Get, GetMulti, Set, SetMulti, Delete and
// Clear return Store errors to the caller.
type Cache struct {
	store   Store
	flight  singleflight.Group
	observe func(ctx context.Context, key string, hit bool)
}

func New(store Store) *Cache { return &Cache{store: store} }

// Store is the Store under c.
func (c *Cache) Store() Store { return c.store }

// Observe has fn told of every key a read (Get, GetMulti, Fetch, FetchMulti) looks up and whether
// it was a hit, with the reader's context: lux's request profile counts them. Call it before the
// cache is used.
func (c *Cache) Observe(fn func(ctx context.Context, key string, hit bool)) { c.observe = fn }

func (c *Cache) seen(ctx context.Context, key string, hit bool) {
	if c.observe != nil {
		c.observe(ctx, key, hit)
	}
}

// Delete removes keys; missing keys are no error.
func (c *Cache) Delete(ctx context.Context, keys ...string) error {
	return c.store.Delete(ctx, keys...)
}

// Clear removes every key of the store.
func (c *Cache) Clear(ctx context.Context) error { return c.store.Clear(ctx) }

// Get returns key's value; ok is false when the key is absent or expired. A stored value that does
// not decode into T (the key holds another type) is an error.
func Get[T any](ctx context.Context, c *Cache, key string) (v T, ok bool, err error) {
	raw, ok, err := c.store.Get(ctx, key)
	if err != nil {
		return v, false, err
	}
	c.seen(ctx, key, ok)
	if !ok {
		return v, false, nil
	}
	if v, err = decode[T](key, raw); err != nil {
		return v, false, err
	}
	return v, true, nil
}

// GetMulti returns the values of the keys that are cached, by key; missing keys are absent from
// the map. A value that does not decode into T is an error.
func GetMulti[T any](ctx context.Context, c *Cache, keys []string) (map[string]T, error) {
	out := make(map[string]T, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	raws, err := c.store.GetMulti(ctx, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		raw, ok := raws[key]
		c.seen(ctx, key, ok)
		if !ok {
			continue
		}
		v, err := decode[T](key, raw)
		if err != nil {
			return nil, err
		}
		out[key] = v
	}
	return out, nil
}

// Set stores v under key for ttl (<= 0: no expiry), replacing any value. A v JSON cannot encode is
// an error and stores nothing.
func Set[T any](ctx context.Context, c *Cache, key string, v T, ttl time.Duration) error {
	raw, err := encode(key, v)
	if err != nil {
		return err
	}
	return c.store.Set(ctx, key, raw, ttl)
}

// SetMulti stores every value of vals for ttl; nothing is stored when one fails to encode.
func SetMulti[T any](ctx context.Context, c *Cache, vals map[string]T, ttl time.Duration) error {
	if len(vals) == 0 {
		return nil
	}
	raws, err := encodeAll(vals)
	if err != nil {
		return err
	}
	return c.store.SetMulti(ctx, raws, ttl)
}

// Fetch returns key's value, or computes it with fn, stores it for ttl (<= 0: no expiry) and
// returns it. Whatever fn returns is cached, nil and false included; an fn error is returned and
// nothing is cached.
//
// Concurrent Fetches of one key in this process run fn once and share its result; when the caller
// whose fn ran was cancelled, the others whose context is still live run fn themselves. A stored
// value that no longer decodes into T (its type changed) counts as missing and is replaced.
func Fetch[T any](ctx context.Context, c *Cache, key string, ttl time.Duration, fn func() (T, error)) (T, error) {
	raw, ok, err := c.store.Get(ctx, key)
	if err != nil {
		slog.Warn("cache: get", "key", key, "err", err)
	}
	if ok {
		if v, err := decode[T](key, raw); err == nil {
			c.seen(ctx, key, true)
			return v, nil
		}
	}
	c.seen(ctx, key, false)
	fill := func() ([]byte, error) {
		v, err := fn()
		if err != nil {
			return nil, err
		}
		raw, err := encode(key, v)
		if err != nil {
			return nil, err
		}
		if err := c.store.Set(context.WithoutCancel(ctx), key, raw, ttl); err != nil {
			slog.Warn("cache: set", "key", key, "err", err)
		}
		return raw, nil
	}
	res, err, shared := c.flight.Do(key, func() (any, error) { return fill() })
	if err != nil && shared && ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		res, err = fill()
	}
	if err != nil {
		var zero T
		return zero, err
	}
	// every caller decodes its own copy of the shared bytes
	return decode[T](key, res.([]byte))
}

// FetchMulti returns the values of keys, computing the missing ones with one fn call: fn gets
// the missing keys (each once, in the order given) and returns values by key. Every value fn
// returns for a requested key is cached for ttl and returned, nil and false included; a key fn
// leaves out is neither cached nor returned, and keys fn was not asked for are ignored. An fn error
// is returned and nothing is cached. Unlike Fetch, concurrent calls do not share fn runs.
func FetchMulti[T any](ctx context.Context, c *Cache, keys []string, ttl time.Duration, fn func(missing []string) (map[string]T, error)) (map[string]T, error) {
	out := make(map[string]T, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	raws, err := c.store.GetMulti(ctx, keys)
	if err != nil {
		slog.Warn("cache: get multi", "keys", len(keys), "err", err)
	}
	var missing []string
	asked := make(map[string]bool, len(keys))
	for _, key := range keys {
		if asked[key] {
			continue
		}
		asked[key] = true
		if raw, ok := raws[key]; ok {
			if v, err := decode[T](key, raw); err == nil {
				c.seen(ctx, key, true)
				out[key] = v
				continue
			}
		}
		c.seen(ctx, key, false)
		missing = append(missing, key)
	}
	if len(missing) == 0 {
		return out, nil
	}
	got, err := fn(missing)
	if err != nil {
		return nil, err
	}
	fresh := make(map[string][]byte, len(missing))
	for _, key := range missing {
		v, ok := got[key]
		if !ok {
			continue
		}
		raw, err := encode(key, v)
		if err != nil {
			return nil, err
		}
		fresh[key] = raw
		if out[key], err = decode[T](key, raw); err != nil {
			return nil, err
		}
	}
	if len(fresh) > 0 {
		if err := c.store.SetMulti(context.WithoutCancel(ctx), fresh, ttl); err != nil {
			slog.Warn("cache: set multi", "keys", len(fresh), "err", err)
		}
	}
	return out, nil
}

func encode(key string, v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("cache: encode %q: %w", key, err)
	}
	return raw, nil
}

func encodeAll[T any](vals map[string]T) (map[string][]byte, error) {
	raws := make(map[string][]byte, len(vals))
	for key, v := range vals {
		raw, err := encode(key, v)
		if err != nil {
			return nil, err
		}
		raws[key] = raw
	}
	return raws, nil
}

func decode[T any](key string, raw []byte) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		var zero T
		return zero, fmt.Errorf("cache: decode %q as %T: %w", key, zero, err)
	}
	return v, nil
}
