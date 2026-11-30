package cache

import (
	"container/list"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

// entryOverhead approximates the bookkeeping memory of one entry (list element, map slot, struct).
const entryOverhead = 64

// defaultMaxDeleted bounds the memory of recent deletes; past it older tokens are refused.
const defaultMaxDeleted = 100_000

type entry struct {
	key     string
	val     []byte
	expires time.Time // zero = never
	cost    int64
	tags    []string
}

// Tag names what an entry is built from, with the token (see Epoch) taken before that was read.
type Tag struct {
	Name  string
	Since uint64
}

// LRU is an in-memory cache of bytes bounded by bytes, with per-entry TTL: lux's row and export
// cache, and the Memory store. It is safe for concurrent use.
//
// An entry may carry tags, the names of what it was built from: deleting a tag removes every
// entry that carries it, as deleting a key removes that key's entry.
//
// Reads that race with deletes are guarded by epochs: take Epoch() before reading the source
// data, then store with SetSince or FetchSince. A key or tag deleted after that token is not
// stored, so a slow read can never put back data older than a concurrent delete.
type LRU struct {
	mu        sync.Mutex
	maxBytes  int64
	usedBytes int64
	lru       *list.List // front = most recently used
	items     map[string]*list.Element
	tagged    map[string]map[string]struct{} // tag -> keys of the entries that carry it
	group     singleflight.Group
	hits      atomic.Int64
	misses    atomic.Int64

	epoch      uint64            // bumped by every Delete and Clear
	deleted    map[string]uint64 // key or tag -> epoch of its last delete
	floor      uint64            // tokens below it are refused: their deletes were forgotten
	maxDeleted int
}

type Stats struct {
	Items    int
	Bytes    int64
	MaxBytes int64
	Hits     int64
	Misses   int64
}

func NewLRU(maxBytes int64) *LRU {
	return &LRU{
		maxBytes:   maxBytes,
		lru:        list.New(),
		items:      map[string]*list.Element{},
		tagged:     map[string]map[string]struct{}{},
		deleted:    map[string]uint64{},
		maxDeleted: defaultMaxDeleted,
	}
}

// Get returns the cached value. The returned slice is shared: callers must not mutate it.
func (c *LRU) Get(key string) ([]byte, bool) {
	c.mu.Lock()
	el, ok := c.items[key]
	if ok {
		e := el.Value.(*entry)
		if !e.expires.IsZero() && !time.Now().Before(e.expires) {
			c.remove(el)
			ok = false
		} else {
			c.lru.MoveToFront(el)
			c.mu.Unlock()
			c.hits.Add(1)
			return e.val, true
		}
	}
	c.mu.Unlock()
	c.misses.Add(1)
	return nil, false
}

// Epoch is a token for SetSince and FetchSince: take it before reading the data to store.
func (c *LRU) Epoch() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.epoch
}

// Set stores val, evicting least recently used entries until it fits. An entry larger than the
// whole cache is not stored. ttl <= 0 means no expiry.
func (c *LRU) Set(key string, val []byte, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set(key, val, ttl, nil)
}

// SetSince stores val only when key was not deleted after the token since nor any tag after its
// own token, and reports whether it did. Deleting a tag's Name later removes the entry.
func (c *LRU) SetSince(key string, val []byte, ttl time.Duration, since uint64, tags ...Tag) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if since < c.floor || c.deleted[key] > since {
		return false
	}
	names := make([]string, len(tags))
	for i, tag := range tags {
		if tag.Since < c.floor || c.deleted[tag.Name] > tag.Since {
			return false
		}
		names[i] = tag.Name
	}
	c.set(key, val, ttl, names)
	return true
}

func (c *LRU) set(key string, val []byte, ttl time.Duration, tags []string) {
	cost := int64(len(key)+len(val)) + entryOverhead
	for _, tag := range tags {
		cost += int64(len(tag))
	}
	var expires time.Time
	if ttl > 0 {
		expires = time.Now().Add(ttl)
	}
	if el, ok := c.items[key]; ok {
		c.remove(el)
	}
	if cost > c.maxBytes {
		return
	}
	for c.usedBytes+cost > c.maxBytes {
		c.remove(c.lru.Back())
	}
	c.items[key] = c.lru.PushFront(&entry{key: key, val: val, expires: expires, cost: cost, tags: tags})
	c.usedBytes += cost
	for _, tag := range tags {
		keys := c.tagged[tag]
		if keys == nil {
			keys = map[string]struct{}{}
			c.tagged[tag] = keys
		}
		keys[key] = struct{}{}
	}
}

// Delete removes keys and the entries tagged with any of them, and keeps reads that started
// earlier from storing them again.
func (c *LRU) Delete(keys ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	for _, key := range keys {
		if el, ok := c.items[key]; ok {
			c.remove(el)
		}
		for tagged := range c.tagged[key] {
			c.remove(c.items[tagged])
		}
		c.deleted[key] = c.epoch
	}
	if len(c.deleted) > c.maxDeleted {
		c.deleted = map[string]uint64{}
		c.floor = c.epoch
	}
}

// Clear removes everything, and keeps reads that started earlier from storing anything.
func (c *LRU) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lru.Init()
	c.items = map[string]*list.Element{}
	c.tagged = map[string]map[string]struct{}{}
	c.usedBytes = 0
	c.epoch++
	c.deleted = map[string]uint64{}
	c.floor = c.epoch
}

// Fetch returns the cached value or computes it with fn, running fn once for concurrent callers.
// An fn error is returned and nothing is cached; a value whose key was deleted while fn ran is
// returned but not cached.
func (c *LRU) Fetch(key string, ttl time.Duration, fn func() ([]byte, error)) ([]byte, error) {
	return c.FetchSince(key, ttl, c.Epoch(), fn)
}

// FetchSince is Fetch for data read at the token since, stored with tags (see SetSince): callers
// with different tokens never share one fn run.
func (c *LRU) FetchSince(key string, ttl time.Duration, since uint64, fn func() ([]byte, error), tags ...Tag) ([]byte, error) {
	if val, ok := c.Get(key); ok {
		return val, nil
	}
	flight := key + "\x00" + strconv.FormatUint(since, 10)
	for _, tag := range tags {
		flight += "\x00" + strconv.FormatUint(tag.Since, 10)
	}
	val, err, _ := c.group.Do(flight, func() (any, error) {
		val, err := fn()
		if err != nil {
			return nil, err
		}
		c.SetSince(key, val, ttl, since, tags...)
		return val, nil
	})
	if err != nil {
		return nil, err
	}
	return val.([]byte), nil
}

func (c *LRU) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{Items: len(c.items), Bytes: c.usedBytes, MaxBytes: c.maxBytes, Hits: c.hits.Load(), Misses: c.misses.Load()}
}

// remove expects c.mu held.
func (c *LRU) remove(el *list.Element) {
	e := c.lru.Remove(el).(*entry)
	delete(c.items, e.key)
	c.usedBytes -= e.cost
	for _, tag := range e.tags {
		keys := c.tagged[tag]
		delete(keys, e.key)
		if len(keys) == 0 {
			delete(c.tagged, tag)
		}
	}
}
