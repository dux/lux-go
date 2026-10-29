package cache

import (
	"sync"
	"time"
)

// TTL is an unbounded in-process map of live values whose entries expire ttl after Set; for a
// few keys of decoded values (provider discovery documents), where Cache would re-encode bytes.
type TTL[V any] struct {
	mu   sync.Mutex
	ttl  time.Duration
	vals map[string]ttlEntry[V]
}

type ttlEntry[V any] struct {
	val V
	exp time.Time
}

func NewTTL[V any](ttl time.Duration) *TTL[V] {
	return &TTL[V]{ttl: ttl, vals: map[string]ttlEntry[V]{}}
}

func (t *TTL[V]) Get(key string) (V, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.vals[key]
	if !ok || time.Now().After(e.exp) {
		var zero V
		return zero, false
	}
	return e.val, true
}

func (t *TTL[V]) Set(key string, v V) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.vals[key] = ttlEntry[V]{val: v, exp: time.Now().Add(t.ttl)}
}

func (t *TTL[V]) Clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.vals = map[string]ttlEntry[V]{}
}
