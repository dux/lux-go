package cache

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// cost of a 1-char key with an n-byte value
func cost(n int) int64 { return int64(1+n) + entryOverhead }

func TestEvictsLeastRecentlyUsedByBytes(t *testing.T) {
	c := NewLRU(3 * cost(10))
	c.Set("a", make([]byte, 10), 0)
	c.Set("b", make([]byte, 10), 0)
	c.Set("c", make([]byte, 10), 0)
	c.Get("a") // b is now the oldest
	c.Set("d", make([]byte, 10), 0)

	for _, tc := range []struct {
		key  string
		want bool
	}{{"a", true}, {"b", false}, {"c", true}, {"d", true}} {
		if _, ok := c.Get(tc.key); ok != tc.want {
			t.Errorf("Get(%q) present = %v, want %v", tc.key, ok, tc.want)
		}
	}
	if s := c.Stats(); s.Bytes != 3*cost(10) || s.Items != 3 {
		t.Errorf("stats = %+v", s)
	}

	// one big entry pushes out several small ones
	c.Set("e", make([]byte, 10+int(cost(10))), 0)
	if s := c.Stats(); s.Items != 2 || s.Bytes > s.MaxBytes {
		t.Errorf("after big set stats = %+v", s)
	}
}

func TestOversizeEntryNotStored(t *testing.T) {
	c := NewLRU(cost(10))
	c.Set("a", make([]byte, 10), 0)
	c.Set("b", make([]byte, 11), 0)
	if _, ok := c.Get("b"); ok {
		t.Error("oversize entry stored")
	}
	if _, ok := c.Get("a"); !ok {
		t.Error("oversize entry evicted existing entries")
	}
	// replacing a key with an oversize value drops the old value
	c.Set("a", make([]byte, 11), 0)
	if _, ok := c.Get("a"); ok {
		t.Error("stale value kept after oversize replace")
	}
}

func TestTTLExpiry(t *testing.T) {
	c := NewLRU(1 << 20)
	c.Set("short", []byte("x"), 20*time.Millisecond)
	c.Set("forever", []byte("y"), 0)
	if _, ok := c.Get("short"); !ok {
		t.Fatal("entry missing before expiry")
	}
	time.Sleep(30 * time.Millisecond)
	if _, ok := c.Get("short"); ok {
		t.Error("expired entry returned")
	}
	if _, ok := c.Get("forever"); !ok {
		t.Error("no-ttl entry expired")
	}
	if s := c.Stats(); s.Items != 1 || s.Bytes != int64(len("forever")+1)+entryOverhead {
		t.Errorf("expired entry not removed: %+v", s)
	}
}

func TestFetchRunsOnceForConcurrentCallers(t *testing.T) {
	c := NewLRU(1 << 20)
	var calls atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]string, 50)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			val, err := c.Fetch("k", 0, func() ([]byte, error) {
				calls.Add(1)
				<-release
				return []byte("v"), nil
			})
			if err != nil {
				t.Error(err)
			}
			results[i] = string(val)
		}()
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("fn ran %d times, want 1", n)
	}
	for i, r := range results {
		if r != "v" {
			t.Fatalf("result %d = %q", i, r)
		}
	}
}

func TestFetchErrorNotCached(t *testing.T) {
	c := NewLRU(1 << 20)
	boom := errors.New("boom")
	if _, err := c.Fetch("k", 0, func() ([]byte, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	val, err := c.Fetch("k", 0, func() ([]byte, error) { return []byte("ok"), nil })
	if err != nil || string(val) != "ok" {
		t.Fatalf("second fetch = %q, %v", val, err)
	}
}

func TestStatsCounts(t *testing.T) {
	c := NewLRU(1 << 20)
	c.Get("a")
	c.Set("a", []byte("1"), 0)
	c.Get("a")
	c.Get("a")
	c.Delete("a")
	c.Get("a")
	s := c.Stats()
	if s.Hits != 2 || s.Misses != 2 || s.Items != 0 || s.Bytes != 0 || s.MaxBytes != 1<<20 {
		t.Errorf("stats = %+v", s)
	}
	c.Set("b", []byte("2"), 0)
	c.Clear()
	if s := c.Stats(); s.Items != 0 || s.Bytes != 0 {
		t.Errorf("after clear = %+v", s)
	}
}

func TestSetSinceRefusesDataOlderThanADelete(t *testing.T) {
	c := NewLRU(1 << 20)
	before := c.Epoch()
	c.Delete("k") // a write committed while the read was running
	if c.SetSince("k", []byte("stale"), 0, before) {
		t.Error("stored data read before the delete")
	}
	if _, ok := c.Get("k"); ok {
		t.Error("stale value present")
	}
	if !c.SetSince("other", []byte("v"), 0, before) {
		t.Error("a delete of another key refused this one")
	}
	if !c.SetSince("k", []byte("fresh"), 0, c.Epoch()) {
		t.Error("refused data read after the delete")
	}

	cleared := c.Epoch()
	c.Clear()
	if c.SetSince("x", []byte("v"), 0, cleared) {
		t.Error("stored data read before Clear")
	}
}

func TestTagDeleteDropsTaggedEntries(t *testing.T) {
	c := NewLRU(1 << 20)
	before := c.Epoch()
	t1, t2 := Tag{Name: "t1", Since: before}, Tag{Name: "t2", Since: before}
	c.SetSince("a", []byte("1"), 0, before, t1)
	c.SetSince("b", []byte("2"), 0, before, t1, t2)
	c.SetSince("c", []byte("3"), 0, before, t2)
	c.Delete("t1")
	for key, want := range map[string]bool{"a": false, "b": false, "c": true} {
		if _, ok := c.Get(key); ok != want {
			t.Errorf("%s cached = %v, want %v", key, ok, want)
		}
	}
	if c.SetSince("d", []byte("4"), 0, before, t2, t1) {
		t.Error("stored data read before a delete of its tag")
	}
	now := c.Epoch()
	if !c.SetSince("d", []byte("4"), 0, before, t2, Tag{Name: "t1", Since: now}) {
		t.Error("refused data whose tag was read after the tag's delete")
	}
}

func TestRemovedEntriesLeaveNoTags(t *testing.T) {
	c := NewLRU(200)
	tag := func(name string) Tag { return Tag{Name: name, Since: c.Epoch()} }
	c.SetSince("a", make([]byte, 100), 0, c.Epoch(), tag("t"))
	c.SetSince("b", make([]byte, 100), 0, c.Epoch(), tag("t")) // evicts a
	c.SetSince("b", []byte("x"), 0, c.Epoch(), tag("u"))       // replaces b, now untagged by t
	if _, ok := c.tagged["t"]; ok {
		t.Errorf("tag t still indexes %v", c.tagged["t"])
	}
	c.Delete("b")
	if len(c.tagged) != 0 {
		t.Errorf("tags left after the last entry went: %v", c.tagged)
	}
}

func TestFetchDoesNotCacheValueDeletedWhileComputing(t *testing.T) {
	c := NewLRU(1 << 20)
	val, err := c.Fetch("k", 0, func() ([]byte, error) {
		c.Delete("k")
		return []byte("old"), nil
	})
	if err != nil || string(val) != "old" {
		t.Fatalf("fetch = %q, %v", val, err)
	}
	if _, ok := c.Get("k"); ok {
		t.Error("value deleted during fn was cached")
	}
	if val, _ := c.Fetch("k", 0, func() ([]byte, error) { return []byte("new"), nil }); string(val) != "new" {
		t.Errorf("refetch = %q", val)
	}
	if _, ok := c.Get("k"); !ok {
		t.Error("fresh value not cached")
	}
}

func TestForgottenDeletesRefuseOlderTokens(t *testing.T) {
	c := NewLRU(1 << 20)
	c.maxDeleted = 2
	old := c.Epoch()
	c.Delete("a")
	c.Delete("b")
	c.Delete("c") // forgets a, b and c
	if c.SetSince("a", []byte("v"), 0, old) {
		t.Error("token from before forgotten deletes accepted")
	}
	if !c.SetSince("a", []byte("v"), 0, c.Epoch()) {
		t.Error("current token refused")
	}
}
