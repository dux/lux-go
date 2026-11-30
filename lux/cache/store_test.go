package cache_test

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dux/lux-go/lux/cache"
	"github.com/dux/lux-go/lux/cache/cachetest"
	"github.com/dux/lux-go/lux/random"
)

func TestMemoryStore(t *testing.T) {
	cachetest.Store(t, func(t *testing.T) cache.Store { return cache.NewMemory(1 << 20) })
}

func TestDirStore(t *testing.T) {
	cachetest.Store(t, func(t *testing.T) cache.Store { return cache.NewDir(filepath.Join(t.TempDir(), "app-cache")) })
}

// TestRedisStore runs against LUX_TEST_REDIS (default redis://localhost:6379/15) and is skipped
// when no server answers there.
func TestRedisStore(t *testing.T) {
	url := cmp.Or(os.Getenv("LUX_TEST_REDIS"), "redis://localhost:6379/15")
	cachetest.Store(t, func(t *testing.T) cache.Store {
		r, err := cache.NewRedis(url, "luxtest:"+random.Hex(8)+":")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := r.Ping(ctx); err != nil {
			t.Skipf("no redis at %s: %v", url, err)
		}
		t.Cleanup(func() {
			_ = r.Clear(context.Background())
			_ = r.Close()
		})
		return r
	})
}

func TestRedisPrefix(t *testing.T) {
	if _, err := cache.NewRedis("redis://localhost:6379/0", ""); err == nil {
		t.Error("an empty prefix is accepted: Clear would empty the whole database")
	}
}

func TestDirUnreadableFileIsMissing(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	d := cache.NewDir(root)
	if err := d.Set(ctx, "k", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(root, "*", "*"))
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	if err := os.WriteFile(files[0], []byte("garbage without a head line"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.Get(ctx, "k"); ok || err != nil {
		t.Errorf("corrupt file = %v %v, want missing", ok, err)
	}
}
