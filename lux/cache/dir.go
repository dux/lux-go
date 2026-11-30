package cache

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// dirSweepEvery is how often a Set starts a sweep of expired files at most.
const dirSweepEvery = time.Hour

// Dir is a Store of one file per key under a directory (e.g. tmp/app-cache): it survives restarts
// and processes on one machine share it. A file is <root>/<2 hex>/<62 hex> by the key's SHA-256,
// so any key is a safe name; it starts with a line of the expiry (Unix ns, 0 = never) and the
// quoted key, then the value. Writes go to a temp file renamed into place, so a reader never sees
// half a value; an unreadable file reads as missing. Expired files are removed when read and by
// a sweep a Set starts at most once an hour.
type Dir struct {
	root      string
	lastSweep atomic.Int64 // Unix ns
}

func NewDir(root string) *Dir {
	d := &Dir{root: root}
	d.lastSweep.Store(time.Now().UnixNano())
	return d
}

func (d *Dir) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	name := hex.EncodeToString(sum[:])
	return filepath.Join(d.root, name[:2], name[2:])
}

func (d *Dir) Get(_ context.Context, key string) ([]byte, bool, error) {
	path := d.path(key)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	expires, stored, val, ok := parseDirFile(data)
	if !ok || stored != key {
		return nil, false, nil
	}
	if expired(expires) {
		_ = os.Remove(path)
		return nil, false, nil
	}
	return val, true, nil
}

func (d *Dir) GetMulti(ctx context.Context, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	for _, key := range keys {
		val, ok, err := d.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		if ok {
			out[key] = val
		}
	}
	return out, nil
}

func (d *Dir) Set(_ context.Context, key string, val []byte, ttl time.Duration) error {
	if err := d.write(key, val, ttl); err != nil {
		return err
	}
	d.maybeSweep()
	return nil
}

func (d *Dir) SetMulti(_ context.Context, vals map[string][]byte, ttl time.Duration) error {
	for key, val := range vals {
		if err := d.write(key, val, ttl); err != nil {
			return err
		}
	}
	d.maybeSweep()
	return nil
}

func (d *Dir) write(key string, val []byte, ttl time.Duration) error {
	var expires int64
	if ttl > 0 {
		expires = time.Now().Add(ttl).UnixNano()
	}
	path := d.path(key)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	head := strconv.FormatInt(expires, 10) + " " + strconv.Quote(key) + "\n"
	_, err = f.WriteString(head)
	if err == nil {
		_, err = f.Write(val)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

func (d *Dir) Delete(_ context.Context, keys ...string) error {
	for _, key := range keys {
		if err := os.Remove(d.path(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Clear removes the directory with everything in it; the next Set creates it again.
func (d *Dir) Clear(context.Context) error { return os.RemoveAll(d.root) }

// maybeSweep starts a sweep when the last one is an hour old; one process sweeps at a time.
func (d *Dir) maybeSweep() {
	last := d.lastSweep.Load()
	now := time.Now().UnixNano()
	if now-last < int64(dirSweepEvery) || !d.lastSweep.CompareAndSwap(last, now) {
		return
	}
	go d.sweep()
}

// sweep removes expired files, and temp files a crashed write left behind.
func (d *Dir) sweep() {
	stale := time.Now().Add(-dirSweepEvery)
	err := filepath.WalkDir(d.root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // removed under us (Clear, another sweep)
			}
			return err
		}
		if e.IsDir() {
			return nil
		}
		if strings.HasPrefix(e.Name(), ".tmp-") {
			if info, err := e.Info(); err == nil && info.ModTime().Before(stale) {
				_ = os.Remove(path)
			}
			return nil
		}
		if expires, ok := readExpiry(path); ok && expired(expires) {
			_ = os.Remove(path)
		}
		return nil
	})
	if err != nil {
		slog.Warn("cache: dir sweep", "dir", d.root, "err", err)
	}
}

// readExpiry reads only the head line of a cache file.
func readExpiry(path string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	head, err := bufio.NewReader(f).ReadString('\n')
	if err != nil {
		return 0, false
	}
	at, _, ok := strings.Cut(head, " ")
	if !ok {
		return 0, false
	}
	expires, err := strconv.ParseInt(at, 10, 64)
	return expires, err == nil
}

func parseDirFile(data []byte) (expires int64, key string, val []byte, ok bool) {
	head, val, ok := bytes.Cut(data, []byte("\n"))
	if !ok {
		return 0, "", nil, false
	}
	at, quoted, ok := strings.Cut(string(head), " ")
	if !ok {
		return 0, "", nil, false
	}
	expires, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return 0, "", nil, false
	}
	if key, err = strconv.Unquote(quoted); err != nil {
		return 0, "", nil, false
	}
	return expires, key, val, true
}

func expired(expires int64) bool { return expires != 0 && time.Now().UnixNano() >= expires }
