package cache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// redisClearBatch is how many keys one Clear round scans and unlinks.
const redisClearBatch = 500

// Redis is a Store on a Redis server, shared by every process and machine that uses it. Every key
// is stored under prefix, which keeps apps sharing a database apart and is what Clear removes, so
// it may not be empty.
type Redis struct {
	client *redis.Client
	prefix string
}

// NewRedis connects to url (redis://[:password@]host:port/db) lazily: the first call reports a
// server that is down.
func NewRedis(url, prefix string) (*Redis, error) {
	if prefix == "" {
		return nil, errors.New("cache: redis needs a key prefix")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("cache: redis url: %w", err)
	}
	return &Redis{client: redis.NewClient(opt), prefix: prefix}, nil
}

// Ping checks the server answers.
func (r *Redis) Ping(ctx context.Context) error { return r.client.Ping(ctx).Err() }

func (r *Redis) Close() error { return r.client.Close() }

func (r *Redis) Get(ctx context.Context, key string) ([]byte, bool, error) {
	val, err := r.client.Get(ctx, r.prefix+key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return val, true, nil
}

func (r *Redis) GetMulti(ctx context.Context, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	vals, err := r.client.MGet(ctx, r.keys(keys)...).Result()
	if err != nil {
		return nil, err
	}
	for i, val := range vals {
		if s, ok := val.(string); ok {
			out[keys[i]] = []byte(s)
		}
	}
	return out, nil
}

func (r *Redis) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error {
	return r.client.Set(ctx, r.prefix+key, val, redisTTL(ttl)).Err()
}

func (r *Redis) SetMulti(ctx context.Context, vals map[string][]byte, ttl time.Duration) error {
	if len(vals) == 0 {
		return nil
	}
	pipe := r.client.Pipeline()
	for key, val := range vals {
		pipe.Set(ctx, r.prefix+key, val, redisTTL(ttl))
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (r *Redis) Delete(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	return r.client.Del(ctx, r.keys(keys)...).Err()
}

// Clear removes the keys under the prefix, a batch at a time (SCAN, then UNLINK), never the whole
// database.
func (r *Redis) Clear(ctx context.Context) error {
	iter := r.client.Scan(ctx, 0, globEscape(r.prefix)+"*", redisClearBatch).Iterator()
	batch := make([]string, 0, redisClearBatch)
	for iter.Next(ctx) {
		if batch = append(batch, iter.Val()); len(batch) == redisClearBatch {
			if err := r.client.Unlink(ctx, batch...).Err(); err != nil {
				return err
			}
			batch = batch[:0]
		}
	}
	if err := iter.Err(); err != nil {
		return err
	}
	if len(batch) > 0 {
		return r.client.Unlink(ctx, batch...).Err()
	}
	return nil
}

func (r *Redis) keys(keys []string) []string {
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = r.prefix + key
	}
	return out
}

// redisTTL: 0 stores without expiry; below a millisecond Redis would refuse it as 0, so it is
// rounded up.
func redisTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return 0
	}
	return max(ttl, time.Millisecond)
}

// globEscape quotes the glob characters of a SCAN MATCH pattern.
func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`).Replace(s)
}
