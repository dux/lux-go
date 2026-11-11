package lux

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestThrottle(t *testing.T) {
	app := newApp(t, nil, nil)
	c := app.NewCtx(context.Background())
	for i := range 2 {
		if err := c.Throttle("ip:1", 1, 2, time.Minute, "slow down"); err != nil {
			t.Fatalf("hit %d: %v", i+1, err)
		}
	}
	var e *Error
	if err := c.Throttle("ip:1", 1, 2, time.Minute, "slow down"); !errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Message != "slow down" {
		t.Errorf("over the limit = %v", err)
	}
	if err := c.Throttle("ip:2", 1, 2, time.Minute, "slow down"); err != nil {
		t.Errorf("another key = %v", err)
	}

	kv := app.KV()
	if wait, err := kv.Throttle(c.Context(), "bytes", 600, 1000, time.Hour); wait != 0 || err != nil {
		t.Errorf("under the limit = %v, %v", wait, err)
	}
	if wait, err := kv.Throttle(c.Context(), "bytes", 600, 1000, time.Hour); wait < 59*time.Minute || wait > time.Hour || err != nil {
		t.Errorf("over the limit wait = %v, %v", wait, err)
	}
	if v, ok, _ := kv.Get(c.Context(), "throttle:bytes"); !ok || string(v) != "1200" {
		t.Errorf("stored total = %q %v", v, ok)
	}
	expire(t, app, "throttle:ip:1")
	if err := c.Throttle("ip:1", 1, 2, time.Minute, "slow down"); err != nil {
		t.Errorf("new window = %v", err)
	}
}
