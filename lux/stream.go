package lux

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/uptrace/bun"
)

// Server-sent event channels: GET /_lux_/stream carries, per browser session, the channels that
// SessionChannels names; Publish fans a message out to every open stream on that channel in
// every process, through Postgres NOTIFY. Wire format: one JSON frame {channel, data} per
// message, {resync: true} when messages may have been lost.

const (
	streamPath    = "/_lux_/stream"
	streamNotify  = "lux_stream"
	streamMaxName = 128
	// MaxStreamPayload is the largest encoded message Publish accepts: NOTIFY refuses payloads of
	// 8000 bytes or more, and the channel name travels inside it.
	MaxStreamPayload = 7900
	streamBuffer     = 256 // queued messages per connection before it is told to resync
	streamPing       = 30 * time.Second
	streamWrite      = 30 * time.Second // one frame to a reader that stopped reading
)

// streamName is "<prefix>:<id>[:<more>]": ASCII [a-zA-Z0-9_.-] parts, at most 128 characters.
var streamName = regexp.MustCompile(`\A[a-zA-Z0-9_.\-]+(?::[a-zA-Z0-9_.\-]+)+\z`)

// ValidChannel reports whether name is a legal channel name.
func ValidChannel(name string) bool {
	return len(name) <= streamMaxName && streamName.MatchString(name)
}

// SessionChannels sets who gets a stream and what it carries, from the connection's session or
// user (c.UserRef(), c.Session()). Nil or empty answers 403, which EventSource treats as final;
// without this call the endpoint answers 501. Names that are not valid channels are dropped.
// The resolver runs after the app's Before hooks, so c.Var is filled.
func (a *App) SessionChannels(fn func(c *Ctx) []string) {
	a.mustNotStart()
	a.streams.resolve = fn
}

// Publish sends data (anything JSON encodes) to every open stream subscribed to channel, in
// every process on the same database, once each process runs Listen (Run does).
// It goes through pg_notify immediately, outside any lux.Tx, so call it after the commit it
// announces. The encoded message may not exceed MaxStreamPayload bytes: send a pointer and let
// the client fetch the detail. Nothing is replayed: a stream receives what is published while it
// is open.
func (a *App) Publish(ctx context.Context, channel string, data any) error {
	if !ValidChannel(channel) {
		return fmt.Errorf("lux: invalid channel name %q (want prefix:id, [a-zA-Z0-9_.-], at most %d characters)", channel, streamMaxName)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("lux: publish %s: %w", channel, err)
	}
	return a.notifyStream(ctx, streamMsg{Channel: channel, Data: raw})
}

// CloseChannel ends every open stream subscribed to channel, in every process. EventSource
// reconnects and SessionChannels decides again: call it after a logout or a revoked role.
func (a *App) CloseChannel(ctx context.Context, channel string) error {
	if !ValidChannel(channel) {
		return fmt.Errorf("lux: invalid channel name %q", channel)
	}
	return a.notifyStream(ctx, streamMsg{Channel: channel, Close: true})
}

// StreamSubscribers is the number of open streams in this process subscribed to channel.
func (a *App) StreamSubscribers(channel string) int {
	h := a.streams
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[channel])
}

// streamMsg is the NOTIFY payload.
type streamMsg struct {
	Channel string          `json:"c"`
	Data    json.RawMessage `json:"d,omitempty"`
	Close   bool            `json:"x,omitempty"`
}

func (a *App) notifyStream(ctx context.Context, m streamMsg) error {
	payload, err := streamPayload(m)
	if err != nil {
		return err
	}
	_, err = a.pool.Exec(ctx, "SELECT pg_notify($1, $2)", streamNotify, payload)
	return err
}

// streamPayload is m as the NOTIFY payload, refused above MaxStreamPayload.
func streamPayload(m streamMsg) (string, error) {
	payload, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	if len(payload) > MaxStreamPayload {
		return "", fmt.Errorf("lux: publish %s: message is %d bytes, the limit is %d; send a pointer and fetch the detail", m.Channel, len(payload), MaxStreamPayload)
	}
	return string(payload), nil
}

// ChangeNotifier is optional: the stream channels told when the object is written (the channel
// of its space, of its board). After a create, update or delete through lux commits, each of
// them, from the stored row as well as the new one, gets
// {"topic": "changed", "keys": ["task/<ref>", "board/<ref>", ...]}: the object, what the
// write dropped through Invalidates and what it announces (Announcer). A client refetches what it shows of those
// (<model>/shorts checks Read), so the keys carry no data. Writes done with plain Bun or SQL
// tell nobody.
type ChangeNotifier interface {
	Channels() []string
}

// changedTopic is the topic of the frames ChangeNotifier channels get.
const changedTopic = "changed"

// notifyChanged sends the "changed" frames of one write of obj (old: the stored row, nil for a
// create) in the write's transaction, so only its commit delivers them. keys is what the write
// dropped besides the object; a frame over MaxStreamPayload carries the object's key alone.
func notifyChanged(ctx context.Context, tx bun.Tx, name, ref string, obj, old Model, keys []change) error {
	var channels []string
	for _, m := range []Model{old, obj} {
		if n, ok := m.(ChangeNotifier); ok {
			for _, ch := range n.Channels() {
				if !ValidChannel(ch) {
					slog.Warn("lux: Channels returned an invalid channel", "model", name, "channel", ch)
				} else if !slices.Contains(channels, ch) {
					channels = append(channels, ch)
				}
			}
		}
	}
	if len(channels) == 0 {
		return nil
	}
	changed := []string{name + "/" + ref}
	for _, k := range keys {
		changed = append(changed, k.name+"/"+k.ref)
	}
	for _, ch := range channels {
		payload, err := changedPayload(ch, changed)
		if err != nil {
			if payload, err = changedPayload(ch, changed[:1]); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "SELECT pg_notify(?, ?)", streamNotify, payload); err != nil {
			return err
		}
	}
	return nil
}

func changedPayload(channel string, keys []string) (string, error) {
	data, err := json.Marshal(map[string]any{"topic": changedTopic, "keys": keys})
	if err != nil {
		return "", err
	}
	return streamPayload(streamMsg{Channel: channel, Data: data})
}

// streamHub is the registry of this process's open streams.
type streamHub struct {
	resolve func(c *Ctx) []string
	mu      sync.Mutex
	subs    map[string]map[*stream]struct{}
	done    chan struct{} // closed when the server shuts down
	once    sync.Once
}

func newStreamHub() *streamHub {
	return &streamHub{subs: map[string]map[*stream]struct{}{}, done: make(chan struct{})}
}

// stream is one open connection.
type stream struct {
	events chan []byte   // ready frames
	wake   chan struct{} // a drop happened: send resync
	lost   atomic.Bool
	closed chan struct{}
	once   sync.Once
}

func (s *stream) close() { s.once.Do(func() { close(s.closed) }) }

func (s *stream) offer(frame []byte) {
	select {
	case s.events <- frame:
	default:
		s.lost.Store(true)
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

func (h *streamHub) add(s *stream, names []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range names {
		if h.subs[n] == nil {
			h.subs[n] = map[*stream]struct{}{}
		}
		h.subs[n][s] = struct{}{}
	}
}

func (h *streamHub) remove(s *stream, names []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range names {
		delete(h.subs[n], s)
		if len(h.subs[n]) == 0 {
			delete(h.subs, n)
		}
	}
}

// deliver fans a NOTIFY payload out to the local streams on its channel.
func (h *streamHub) deliver(payload string) {
	var m streamMsg
	if err := json.Unmarshal([]byte(payload), &m); err != nil || m.Channel == "" {
		return
	}
	h.mu.Lock()
	targets := make([]*stream, 0, len(h.subs[m.Channel]))
	for s := range h.subs[m.Channel] {
		targets = append(targets, s)
	}
	h.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	if m.Close {
		for _, s := range targets {
			s.close()
		}
		return
	}
	if m.Data == nil {
		m.Data = json.RawMessage("null")
	}
	frame, err := json.Marshal(struct {
		Channel string          `json:"channel"`
		Data    json.RawMessage `json:"data"`
	}{m.Channel, m.Data})
	if err != nil {
		return
	}
	frame = append(append([]byte("data: "), frame...), '\n', '\n')
	for _, s := range targets {
		s.offer(frame)
	}
}

// resyncAll tells every local stream that messages may have been lost (the listener reconnected).
func (h *streamHub) resyncAll() {
	h.mu.Lock()
	all := map[*stream]struct{}{}
	for _, set := range h.subs {
		for s := range set {
			all[s] = struct{}{}
		}
	}
	h.mu.Unlock()
	for s := range all {
		s.lost.Store(true)
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// endStreams ends every open stream and refuses new ones; Run does it before it shuts the
// server down, and Close does too.
func (a *App) endStreams() { a.streams.once.Do(func() { close(a.streams.done) }) }

func (a *App) serveStream(c *Ctx) error {
	h := a.streams
	if h.resolve == nil {
		c.W.WriteHeader(http.StatusNotImplemented)
		return nil
	}
	var names []string
	seen := map[string]bool{}
	for _, n := range h.resolve(c) {
		if !ValidChannel(n) {
			slog.Warn("lux: SessionChannels returned an invalid channel", "channel", n)
			continue
		}
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		c.W.WriteHeader(http.StatusForbidden)
		return nil
	}
	select {
	case <-h.done:
		c.W.WriteHeader(http.StatusServiceUnavailable)
		return nil
	default:
	}

	rc := http.NewResponseController(c.W)
	// the server's read and write deadlines are meant for one request, not a stream
	_ = rc.SetReadDeadline(time.Time{})
	hd := c.W.Header()
	hd.Set("Content-Type", "text/event-stream; charset=utf-8")
	hd.Set("Cache-Control", "no-cache, no-transform")
	hd.Set("X-Accel-Buffering", "no") // nginx: do not buffer
	c.W.WriteHeader(http.StatusOK)

	s := &stream{events: make(chan []byte, streamBuffer), wake: make(chan struct{}, 1), closed: make(chan struct{})}
	h.add(s, names)
	defer h.remove(s, names)

	write := func(b []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(streamWrite))
		if _, err := c.W.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	// the reconnect delay is randomised so a deploy does not bring every tab back at once
	if !write(fmt.Appendf(nil, "retry: %d\n: connected\n\n", 1000+rand.IntN(4000))) {
		return nil
	}
	ping := time.NewTicker(streamPing)
	defer ping.Stop()
	reqDone := c.R.Context().Done()
	for {
		select {
		case frame := <-s.events:
			if !write(frame) {
				return nil
			}
		case <-s.wake:
			if !s.lost.Swap(false) {
				continue
			}
			for drained := false; !drained; { // what is queued is stale next to a resync
				select {
				case <-s.events:
				default:
					drained = true
				}
			}
			if !write([]byte("data: {\"resync\":true}\n\n")) {
				return nil
			}
		case <-ping.C:
			if !write([]byte(": ping\n\n")) {
				return nil
			}
		case <-s.closed:
			return nil
		case <-h.done:
			return nil
		case <-reqDone:
			return nil
		}
	}
}
