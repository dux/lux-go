package lux

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// streamApp is an app whose streams carry the channels named in the X-Test-Channels header.
func streamApp(t *testing.T) *App {
	t.Helper()
	app := newApp(t, nil, nil)
	app.SessionChannels(func(c *Ctx) []string {
		return strings.Fields(c.R.Header.Get("X-Test-Channels"))
	})
	return app
}

// streamServer serves app; cleanup ends its streams first, since httptest's Close waits for them.
func streamServer(t *testing.T, app *App) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(func() { app.endStreams(); srv.Close() })
	return srv
}

type sseConn struct {
	resp  *http.Response
	lines chan string
}

func openStream(t *testing.T, url, channels string) *sseConn {
	t.Helper()
	req, _ := http.NewRequest("GET", url+streamPath, nil)
	req.Header.Set("X-Test-Channels", channels)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	c := &sseConn{resp: resp, lines: make(chan string, 64)}
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
	}()
	return c
}

// next is the next non-empty line that is not the handshake.
func (c *sseConn) next(t *testing.T) string {
	t.Helper()
	for {
		select {
		case l, ok := <-c.lines:
			if !ok {
				return ""
			}
			if l == "" || strings.HasPrefix(l, "retry:") || strings.HasPrefix(l, ":") {
				continue
			}
			return l
		case <-time.After(3 * time.Second):
			t.Fatal("no frame within 3s")
		}
	}
}

func waitSubscribers(t *testing.T, app *App, channel string, n int) {
	t.Helper()
	for range 300 {
		if app.StreamSubscribers(channel) == n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s has %d subscribers, want %d", channel, app.StreamSubscribers(channel), n)
}

func TestStreamCrossProcess(t *testing.T) {
	server := streamApp(t)
	srv := streamServer(t, server)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go server.Listen(ctx)
	waitListening(t, server.pool)

	conn := openStream(t, srv.URL, "user:ann other:1")
	if ct := conn.resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type = %q", ct)
	}
	waitSubscribers(t, server, "user:ann", 1)

	publisher := openApp(t, server.Config, server.pool.Config()) // another process: own pool, no Listen
	if err := publisher.Publish(ctx, "user:bob", map[string]any{"n": 0}); err != nil {
		t.Fatal(err)
	}
	if err := publisher.Publish(ctx, "user:ann", map[string]any{"count": 3, "topic": "inbox:1"}); err != nil {
		t.Fatal(err)
	}
	// user:bob is not on this stream, so the first frame is the one for user:ann
	got := conn.next(t)
	want := `data: {"channel":"user:ann","data":{"count":3,"topic":"inbox:1"}}`
	if got != want {
		t.Fatalf("frame = %s, want %s", got, want)
	}
}

func TestStreamGuestAndUnconfigured(t *testing.T) {
	app := streamApp(t)
	srv := streamServer(t, app)
	resp, err := http.Get(srv.URL + streamPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("guest status = %d, want 403", resp.StatusCode)
	}

	bare := newApp(t, nil, nil)
	srv2 := streamServer(t, bare)
	resp, err = http.Get(srv2.URL + streamPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("no resolver status = %d, want 501", resp.StatusCode)
	}
}

func TestStreamInvalidChannelsRejected(t *testing.T) {
	app := streamApp(t)
	ctx := context.Background()
	for _, name := range []string{"", "user", "user:", ":1", "user:a b", "user:a|b", "user:é", "user::1", strings.Repeat("a", 127) + ":b"} {
		if ValidChannel(name) {
			t.Errorf("ValidChannel(%q) = true", name)
		}
		if err := app.Publish(ctx, name, 1); err == nil {
			t.Errorf("Publish(%q) succeeded", name)
		}
	}
	for _, name := range []string{"user:42", "org:7:feed", "wo-zip:a.b_c", strings.Repeat("a", 126) + ":b"} {
		if !ValidChannel(name) {
			t.Errorf("ValidChannel(%q) = false", name)
		}
	}
	if err := app.Publish(ctx, "user:1", strings.Repeat("x", MaxStreamPayload)); err == nil {
		t.Error("oversized payload accepted")
	}
	if err := app.Publish(ctx, "user:1", make(chan int)); err == nil {
		t.Error("unencodable payload accepted")
	}

	// a resolver naming an invalid channel gets a guest's answer
	app.SessionChannels(func(c *Ctx) []string { return []string{"nope", "user:a b"} })
	srv := streamServer(t, app)
	resp, err := http.Get(srv.URL + streamPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestStreamCloseChannel(t *testing.T) {
	app := streamApp(t)
	srv := streamServer(t, app)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go app.Listen(ctx)
	waitListening(t, app.pool)

	conn := openStream(t, srv.URL, "user:closeme")
	waitSubscribers(t, app, "user:closeme", 1)
	if err := app.CloseChannel(ctx, "user:closeme"); err != nil {
		t.Fatal(err)
	}
	if got := conn.next(t); got != "" {
		t.Fatalf("stream still open: %q", got)
	}
	waitSubscribers(t, app, "user:closeme", 0)
}

// A committed write tells the channels its object names which keys it changed; a rolled back
// one tells nobody.
func TestStreamChangedKeys(t *testing.T) {
	app := newApp(t, nil, registerFolders)
	app.SessionChannels(func(c *Ctx) []string { return strings.Fields(c.R.Header.Get("X-Test-Channels")) })
	srv := streamServer(t, app)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go app.Listen(ctx)
	waitListening(t, app.pool)
	c := system(app)
	d := &drive{Name: "D"}
	mustCreate(t, c, d)
	f := &folder{Name: "F", DriveRef: d.Ref}
	mustCreate(t, c, f)

	conn := openStream(t, srv.URL, "folder:"+f.Ref)
	waitSubscribers(t, app, "folder:"+f.Ref, 1)
	rollback := errors.New("rolled back")
	if err := Tx(c, func(c *Ctx) error { mustCreate(t, c, &file{Name: "gone", FolderRef: f.Ref}); return rollback }); err != rollback {
		t.Fatalf("tx = %v", err)
	}
	x := &file{Name: "x", FolderRef: f.Ref}
	mustCreate(t, c, x)

	var frame struct {
		Channel string
		Data    struct {
			Topic string
			Keys  []string
		}
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(conn.next(t), "data: ")), &frame); err != nil {
		t.Fatal(err)
	}
	keys := frame.Data.Keys
	if frame.Channel != "folder:"+f.Ref || frame.Data.Topic != "changed" || len(keys) != 3 || keys[0] != "file/"+x.Ref ||
		!slices.Contains(keys, "folder/"+f.Ref) || !slices.Contains(keys, "drive/"+d.Ref) {
		t.Fatalf("frame = %+v, want file x, its folder and drive on folder:%s", frame, f.Ref)
	}
}

func TestStreamSlowConsumerResyncs(t *testing.T) {
	h := newStreamHub()
	s := &stream{events: make(chan []byte, 2), wake: make(chan struct{}, 1), closed: make(chan struct{})}
	h.add(s, []string{"user:slow"})
	for range 5 {
		h.deliver(`{"c":"user:slow","d":1}`)
	}
	if !s.lost.Load() {
		t.Fatal("overflow did not mark the stream lost")
	}
	select {
	case <-s.wake:
	default:
		t.Fatal("overflow did not wake the writer")
	}
	if len(s.events) != 2 {
		t.Errorf("queued = %d, want 2 (the rest dropped)", len(s.events))
	}
}

func TestStreamResyncFrame(t *testing.T) {
	server := streamApp(t)
	srv := streamServer(t, server)
	conn := openStream(t, srv.URL, "user:ann")
	waitSubscribers(t, server, "user:ann", 1)
	server.streams.resyncAll()
	if got := conn.next(t); got != `data: {"resync":true}` {
		t.Fatalf("frame = %q", got)
	}
}

func TestStreamShutdownEndsStreams(t *testing.T) {
	app := streamApp(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: app.Handler(), WriteTimeout: serverWriteTimeout}
	hs.RegisterOnShutdown(app.endStreams)
	go func() { _ = hs.Serve(ln) }()

	conn := openStream(t, "http://"+ln.Addr().String(), "user:ann")
	waitSubscribers(t, app, "user:ann", 1)

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := hs.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("shutdown took %v", d)
	}
	if got := conn.next(t); got != "" {
		t.Errorf("stream still open: %q", got)
	}
}
