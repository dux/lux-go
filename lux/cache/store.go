package cache

import (
	"context"
	"time"
)

// Store is the byte storage under a Cache. Memory, Dir and Redis implement it, and so can an
// app's own; cachetest.Store checks an implementation against these rules:
//
//   - Get and GetMulti report an absent or expired key as missing, never as an error; GetMulti
//     returns only the keys it found, and nothing for no keys.
//   - Set and SetMulti replace a key's value and expiry; ttl <= 0 stores without expiry.
//   - Delete of a missing key is no error, Delete with no keys does nothing, and Clear removes
//     only this store's keys.
//   - An error is a failure of the backend (I/O, network), never a missing key.
//
// A Store may keep the val slice it is given and hand out the slice it holds, so neither side
// mutates one after the call; Cache never does.
type Store interface {
	Get(ctx context.Context, key string) (val []byte, ok bool, err error)
	GetMulti(ctx context.Context, keys []string) (map[string][]byte, error)
	Set(ctx context.Context, key string, val []byte, ttl time.Duration) error
	SetMulti(ctx context.Context, vals map[string][]byte, ttl time.Duration) error
	Delete(ctx context.Context, keys ...string) error
	Clear(ctx context.Context) error
}

var (
	_ Store = (*Memory)(nil)
	_ Store = (*Dir)(nil)
	_ Store = (*Redis)(nil)
)

// Memory is the in-process Store, an LRU bounded by bytes: the fastest, but every process has its
// own, so a Delete in one process leaves the others' copies until they expire.
type Memory struct{ lru *LRU }

func NewMemory(maxBytes int64) *Memory { return &Memory{lru: NewLRU(maxBytes)} }

func (m *Memory) Get(_ context.Context, key string) ([]byte, bool, error) {
	val, ok := m.lru.Get(key)
	return val, ok, nil
}

func (m *Memory) GetMulti(_ context.Context, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	for _, key := range keys {
		if val, ok := m.lru.Get(key); ok {
			out[key] = val
		}
	}
	return out, nil
}

// Set stores val; a value larger than the whole store is not kept (a later Get misses).
func (m *Memory) Set(_ context.Context, key string, val []byte, ttl time.Duration) error {
	m.lru.Set(key, val, ttl)
	return nil
}

func (m *Memory) SetMulti(_ context.Context, vals map[string][]byte, ttl time.Duration) error {
	for key, val := range vals {
		m.lru.Set(key, val, ttl)
	}
	return nil
}

func (m *Memory) Delete(_ context.Context, keys ...string) error {
	if len(keys) > 0 {
		m.lru.Delete(keys...)
	}
	return nil
}

func (m *Memory) Clear(context.Context) error {
	m.lru.Clear()
	return nil
}

// Stats are the LRU's counters.
func (m *Memory) Stats() Stats { return m.lru.Stats() }
