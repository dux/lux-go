package lux

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

const notifyChannel = "lux_cache"

// Listen drops cached exports that other processes changed, from LISTEN lux_cache notifications,
// until ctx ends. Run starts it; tests call it directly. After a lost connection it clears the
// whole cache, since notifications may have been missed.
func (a *App) Listen(ctx context.Context) {
	reconnect := false
	for ctx.Err() == nil {
		err := a.listen(ctx, reconnect)
		if ctx.Err() != nil {
			return
		}
		slog.Error("lux: cache listener", "err", err)
		reconnect = true
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (a *App) listen(ctx context.Context, reconnect bool) error {
	conn, err := a.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "LISTEN "+notifyChannel); err != nil {
		return err
	}
	if reconnect {
		a.cache.Clear()
	}
	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			// the conn may still be in LISTEN state or broken; never return it to the pool
			_ = conn.Hijack().Close(context.Background())
			return err
		}
		if name, ref, ok := strings.Cut(n.Payload, "/"); ok {
			a.dropCached(name, ref)
		}
	}
}

func exportKey(name, ref string, full bool) string {
	if full {
		return "export/" + name + "/" + ref + "/full"
	}
	return "export/" + name + "/" + ref + "/small"
}

func rowKey(name, ref string) string { return "row/" + name + "/" + ref }

// dropCached forgets everything cached for one object: its exports and its row.
func (a *App) dropCached(name, ref string) {
	a.cache.Delete(exportKey(name, ref, false), exportKey(name, ref, true), rowKey(name, ref))
}
