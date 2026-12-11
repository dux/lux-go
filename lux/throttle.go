package lux

import (
	"context"
	"time"
)

// Throttle adds n to key's total in a fixed window (the KV key "throttle:"+key, see IncrBy);
// over limit it returns the time left in the window, at least a second, else 0.
func (k *KV) Throttle(ctx context.Context, key string, n, limit int64, window time.Duration) (time.Duration, error) {
	total, until, err := k.IncrUntil(ctx, "throttle:"+key, n, window)
	if err != nil || total <= limit {
		return 0, err
	}
	return max(until.Sub(k.now()), time.Second), nil
}

// Throttle adds n to key's window total (KV.Throttle) and answers Invalid(msg) once it is over
// limit.
func (c *Ctx) Throttle(key string, n, limit int64, window time.Duration, msg string) error {
	if wait, err := c.App.KV().Throttle(c.Context(), key, n, limit, window); err != nil || wait == 0 {
		return err
	}
	return Invalid(msg)
}
