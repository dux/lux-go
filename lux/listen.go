package lux

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

const notifyChannel = "lux_cache"

// Listen drops cached exports that other processes changed, from LISTEN lux_cache notifications,
// delivers published stream messages (LISTEN lux_stream) to this process's open streams and
// hands job wake-ups (LISTEN lux_jobs) to the job runner, until ctx ends. Run
// starts it; tests call it directly. After a lost connection it clears the whole cache and tells
// every stream to resync, since notifications may have been missed.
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
	if _, err := conn.Exec(ctx, "LISTEN "+streamNotify); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "LISTEN "+jobNotify); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "LISTEN "+notifyChannel); err != nil {
		return err
	}
	if reconnect {
		a.rows.Clear()
		a.streams.resyncAll()
	}
	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			// the conn may still be in LISTEN state or broken; never return it to the pool
			_ = conn.Hijack().Close(context.Background())
			return err
		}
		if n.Channel == streamNotify {
			a.streams.deliver(n.Payload)
			continue
		}
		if n.Channel == jobNotify {
			a.jobNotified()
			continue
		}
		if key, ok := strings.CutPrefix(n.Payload, touchPrefix); ok {
			if name, ref, ok := strings.Cut(key, "/"); ok {
				a.rows.Delete(rowKey(name, ref))
			}
		} else if name, ref, ok := strings.Cut(n.Payload, "/"); ok {
			a.dropCached(name, ref)
		}
	}
}

// objTag tags every lux.Cached entry built on one object.
func objTag(name, ref string) string { return "obj/" + name + "/" + ref }

func rowKey(name, ref string) string { return "row/" + name + "/" + ref }

// dropCached forgets everything cached for one object: its row and every lux.Cached entry it is
// a dep of.
func (a *App) dropCached(name, ref string) {
	a.rows.Delete(objTag(name, ref), rowKey(name, ref))
}
