package lux

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/dux/lux-go/lux/cache"
)

// redisPingTimeout bounds the check at start that the configured Redis answers.
const redisPingTimeout = 2 * time.Second

// Cache is the app's cache on the store cache.store names (memory, dir or redis): read and write
// it with cache.Get, cache.GetMulti, cache.Set, cache.SetMulti, cache.Fetch and cache.FetchMulti.
func (a *App) Cache() *cache.Cache { return a.cache }

// RowCache is lux's own in-memory cache of rows and exports (lux.Cached), invalidated across
// processes; apps read its Stats.
func (a *App) RowCache() *cache.LRU { return a.rows }

// newAppCache builds the store cfg names ("" is memory, for a config built in code), with its
// lookups counted in the request profile; a Redis that does not answer stops the start.
func newAppCache(cfg *Config) (*cache.Cache, error) {
	store, err := newStore(cfg)
	if err != nil {
		return nil, err
	}
	c := cache.New(store)
	c.Observe(func(ctx context.Context, key string, hit bool) { recordCache(ctx, "app", key, hit) })
	return c, nil
}

func newStore(cfg *Config) (cache.Store, error) {
	c := cfg.Cache
	switch c.Store {
	case "", "memory":
		return cache.NewMemory(int64(c.MaxMB) << 20), nil
	case "dir":
		return cache.NewDir(c.Dir), nil
	case "redis":
		r, err := cache.NewRedis(c.Redis, c.Prefix)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), redisPingTimeout)
		defer cancel()
		if err := r.Ping(ctx); err != nil {
			_ = r.Close()
			return nil, fmt.Errorf("lux: cache.redis %s: %w", c.Redis, err)
		}
		return r, nil
	}
	return nil, fmt.Errorf("lux: unknown cache.store %q", c.Store)
}

// closeAppCache closes a store that holds connections (Redis).
func (a *App) closeAppCache() {
	if c, ok := a.cache.Store().(io.Closer); ok {
		_ = c.Close()
	}
}
