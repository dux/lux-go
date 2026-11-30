package cache_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dux/lux-go/lux/cache"
)

func newCache() *cache.Cache { return cache.New(cache.NewMemory(1 << 20)) }

// fetchTwice fetches key twice with fn returning v, and reports how often fn ran and what came back.
func fetchTwice[T any](t *testing.T, c *cache.Cache, key string, v T) (runs int, got T) {
	t.Helper()
	for range 2 {
		var err error
		got, err = cache.Fetch(context.Background(), c, key, time.Minute, func() (T, error) {
			runs++
			return v, nil
		})
		if err != nil {
			t.Fatalf("Fetch %s: %v", key, err)
		}
	}
	return runs, got
}

func TestFetchCachesEmptyValues(t *testing.T) {
	c := newCache()
	type user struct{ Name string }
	checks := []struct {
		name string
		run  func() (int, bool)
	}{
		{"nil pointer", func() (int, bool) { n, got := fetchTwice[*user](t, c, "nil", nil); return n, got == nil }},
		{"false", func() (int, bool) { n, got := fetchTwice(t, c, "false", false); return n, !got }},
		{"zero", func() (int, bool) { n, got := fetchTwice(t, c, "zero", 0); return n, got == 0 }},
		{"empty string", func() (int, bool) { n, got := fetchTwice(t, c, "empty", ""); return n, got == "" }},
		{"empty slice", func() (int, bool) {
			n, got := fetchTwice(t, c, "slice", []string{})
			return n, got != nil && len(got) == 0
		}},
		{"nil slice", func() (int, bool) { n, got := fetchTwice[[]string](t, c, "nilslice", nil); return n, got == nil }},
		{"struct", func() (int, bool) { n, got := fetchTwice(t, c, "struct", user{"Ana"}); return n, got.Name == "Ana" }},
	}
	for _, ch := range checks {
		if runs, ok := ch.run(); runs != 1 || !ok {
			t.Errorf("%s: fn ran %d times, value ok %v", ch.name, runs, ok)
		}
	}
	if v, ok, err := cache.Get[bool](context.Background(), c, "false"); !ok || v || err != nil {
		t.Errorf("Get cached false = %v %v %v, want a hit", v, ok, err)
	}
}

func TestFetchDoesNotCacheErrors(t *testing.T) {
	ctx := context.Background()
	c := newCache()
	boom := errors.New("boom")
	if _, err := cache.Fetch(ctx, c, "k", time.Minute, func() (int, error) { return 1, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, ok, _ := cache.Get[int](ctx, c, "k"); ok {
		t.Fatal("a failed fetch was cached")
	}
	if v, err := cache.Fetch(ctx, c, "k", time.Minute, func() (int, error) { return 2, nil }); v != 2 || err != nil {
		t.Fatalf("retry = %v %v", v, err)
	}
}

func TestReadsAreCopies(t *testing.T) {
	ctx := context.Background()
	c := newCache()
	if err := cache.Set(ctx, c, "list", []string{"a", "b"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	got, _, _ := cache.Get[[]string](ctx, c, "list")
	got[0] = "changed"
	if again, _, _ := cache.Get[[]string](ctx, c, "list"); again[0] != "a" {
		t.Errorf("a caller's change reached the cache: %v", again)
	}
}

func TestTypeMismatch(t *testing.T) {
	ctx := context.Background()
	c := newCache()
	if err := cache.Set(ctx, c, "k", "text", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := cache.Get[int](ctx, c, "k"); ok || err == nil || !strings.Contains(err.Error(), `"k"`) {
		t.Errorf("Get as another type = %v %v, want a decode error naming the key", ok, err)
	}
	if _, err := cache.GetMulti[int](ctx, c, []string{"k"}); err == nil {
		t.Error("GetMulti as another type is no error")
	}
	// a type changed by a deploy: Fetch replaces the old value
	if v, err := cache.Fetch(ctx, c, "k", time.Minute, func() (int, error) { return 7, nil }); v != 7 || err != nil {
		t.Errorf("Fetch over another type = %v %v", v, err)
	}
	if v, ok, err := cache.Get[int](ctx, c, "k"); v != 7 || !ok || err != nil {
		t.Errorf("after Fetch = %v %v %v", v, ok, err)
	}
}

func TestEncodeError(t *testing.T) {
	ctx := context.Background()
	c := newCache()
	if err := cache.Set(ctx, c, "fn", func() {}, time.Minute); err == nil {
		t.Error("Set of a func is no error")
	}
	if err := cache.SetMulti(ctx, c, map[string]any{"ok": 1, "bad": make(chan int)}, time.Minute); err == nil {
		t.Error("SetMulti with a chan is no error")
	}
	if _, ok, _ := cache.Get[int](ctx, c, "ok"); ok {
		t.Error("SetMulti stored part of a failed batch")
	}
	if _, err := cache.Fetch(ctx, c, "ch", time.Minute, func() (chan int, error) { return make(chan int), nil }); err == nil {
		t.Error("Fetch of a chan is no error")
	}
}

func TestFetchRunsOnceForConcurrentCallers(t *testing.T) {
	c := newCache()
	var runs atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]int, 20)
	for i := range results {
		wg.Go(func() {
			v, err := cache.Fetch(context.Background(), c, "k", time.Minute, func() (int, error) {
				runs.Add(1)
				<-release
				return 42, nil
			})
			if err != nil {
				t.Error(err)
			}
			results[i] = v
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if runs.Load() != 1 || slices.ContainsFunc(results, func(v int) bool { return v != 42 }) {
		t.Errorf("fn ran %d times, results %v", runs.Load(), results)
	}
}

func TestFetchCancelledLeader(t *testing.T) {
	c := newCache()
	leaderCtx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	leaderErr := make(chan error, 1)
	go func() {
		_, err := cache.Fetch(leaderCtx, c, "k", time.Minute, func() (int, error) {
			close(started)
			<-leaderCtx.Done()
			return 0, leaderCtx.Err()
		})
		leaderErr <- err
	}()
	<-started
	follower := make(chan int, 1)
	go func() {
		v, err := cache.Fetch(context.Background(), c, "k", time.Minute, func() (int, error) { return 42, nil })
		if err != nil {
			t.Error(err)
		}
		follower <- v
	}()
	time.Sleep(50 * time.Millisecond) // the follower joins the leader's run
	cancel()
	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Errorf("leader err = %v", err)
	}
	if v := <-follower; v != 42 {
		t.Errorf("follower got %v, want its own run's 42", v)
	}
}

func TestFetchMulti(t *testing.T) {
	ctx := context.Background()
	c := newCache()
	if err := cache.SetMulti(ctx, c, map[string]*int{"a": new(1), "gone": nil}, time.Minute); err != nil {
		t.Fatal(err)
	}
	var asked [][]string
	fn := func(missing []string) (map[string]*int, error) {
		asked = append(asked, missing)
		return map[string]*int{"b": new(2), "none": nil, "extra": new(9)}, nil // "skip" left out
	}
	keys := []string{"a", "b", "gone", "b", "none", "skip"}
	got, err := cache.FetchMulti(ctx, c, keys, time.Minute, fn)
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || !slices.Equal(asked[0], []string{"b", "none", "skip"}) {
		t.Errorf("fn asked %q, want the missing keys once, in order", asked)
	}
	if len(got) != 4 || *got["a"] != 1 || *got["b"] != 2 || got["gone"] != nil || got["none"] != nil {
		t.Errorf("got %v", got)
	}
	if _, ok := got["skip"]; ok {
		t.Error("a key fn left out is returned")
	}
	if _, ok, _ := cache.Get[*int](ctx, c, "extra"); ok {
		t.Error("a key fn was not asked for is cached")
	}
	again, err := cache.FetchMulti(ctx, c, keys, time.Minute, fn)
	if err != nil || len(asked) != 2 || !slices.Equal(asked[1], []string{"skip"}) || len(again) != 4 {
		t.Errorf("second call asked %q, got %v %v: cached nils must not be asked again", asked, again, err)
	}

	boom := errors.New("boom")
	if _, err := cache.FetchMulti(ctx, c, []string{"x"}, time.Minute, func([]string) (map[string]*int, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Errorf("fn error = %v", err)
	}
	if none, err := cache.FetchMulti(ctx, c, nil, time.Minute, fn); err != nil || len(none) != 0 || len(asked) != 2 {
		t.Errorf("no keys = %v %v, fn asked %d times", none, err, len(asked))
	}
}

// failing is a Store whose backend is down.
type failing struct{}

var errDown = errors.New("down")

func (failing) Get(context.Context, string) ([]byte, bool, error) { return nil, false, errDown }
func (failing) GetMulti(context.Context, []string) (map[string][]byte, error) {
	return nil, errDown
}
func (failing) Set(context.Context, string, []byte, time.Duration) error { return errDown }
func (failing) SetMulti(context.Context, map[string][]byte, time.Duration) error {
	return errDown
}
func (failing) Delete(context.Context, ...string) error { return errDown }
func (failing) Clear(context.Context) error             { return errDown }

func TestStoreDown(t *testing.T) {
	ctx := context.Background()
	c := cache.New(failing{})
	if v, err := cache.Fetch(ctx, c, "k", time.Minute, func() (int, error) { return 5, nil }); v != 5 || err != nil {
		t.Errorf("Fetch with the store down = %v %v, want the computed value", v, err)
	}
	got, err := cache.FetchMulti(ctx, c, []string{"a"}, time.Minute, func([]string) (map[string]int, error) {
		return map[string]int{"a": 1}, nil
	})
	if err != nil || got["a"] != 1 {
		t.Errorf("FetchMulti with the store down = %v %v", got, err)
	}
	if _, _, err := cache.Get[int](ctx, c, "k"); !errors.Is(err, errDown) {
		t.Errorf("Get err = %v", err)
	}
	if err := cache.Set(ctx, c, "k", 1, time.Minute); !errors.Is(err, errDown) {
		t.Errorf("Set err = %v", err)
	}
	if err := c.Delete(ctx, "k"); !errors.Is(err, errDown) {
		t.Errorf("Delete err = %v", err)
	}
}
