// Package lux is a small web framework: AuthCog sign-in, Postgres models with auto-migrate,
// per-model policies, cached exporters and a POST-only JSON API with generated docs.
package lux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dux/lux-go/lux/cache"
	"github.com/jackc/pgx/v5/pgxpool"
)

type HandlerFunc func(c *Ctx) error

type App struct {
	Config *Config
	// Exchange trades an AuthCog callback for the profile; tests replace it.
	Exchange func(ctx context.Context, realm, dest, callback string) (Profile, error)

	mux     *http.ServeMux
	pool    *pgxpool.Pool
	cache   *cache.Cache
	models  []*schema
	byName  map[string]*schema
	byType  map[reflect.Type]*schema
	actions map[string]*action
	users   *userSource
	before  []HandlerFunc

	mu      sync.Mutex
	started bool
	handler http.Handler
}

// New loads config/config.yaml into cfg and connects to the database.
func New(cfg interface{ luxConfig() *Config }) (*App, error) {
	if err := LoadConfig(cfg, "config/config.yaml"); err != nil {
		return nil, err
	}
	c := cfg.luxConfig()
	poolCfg, err := pgxpool.ParseConfig(c.DB.URL)
	if err != nil {
		return nil, fmt.Errorf("config: db.url: %w", err)
	}
	poolCfg.MaxConns = c.DB.MaxConns
	if c.DB.StatementTimeout > 0 {
		poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(c.DB.StatementTimeout.Milliseconds(), 10)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return nil, err
	}
	return NewWithPool(c, pool), nil
}

// NewWithPool builds an app from a ready config and pool, without reading a file.
func NewWithPool(cfg *Config, pool *pgxpool.Pool) *App {
	return &App{
		Config:   cfg,
		Exchange: exchangeProfile,
		mux:      http.NewServeMux(),
		pool:     pool,
		cache:    cache.New(int64(cfg.Cache.MaxMB) << 20),
		byName:   map[string]*schema{},
		byType:   map[reflect.Type]*schema{},
		actions:  map[string]*action{},
	}
}

func (a *App) DB() *pgxpool.Pool { return a.pool }

func (a *App) Cache() *cache.Cache { return a.cache }

// NewCtx is a guest context outside any request, for seeds and jobs; wrap it in AsSystem to skip
// policies.
func (a *App) NewCtx(ctx context.Context) *Ctx { return &Ctx{App: a, ctx: ctx, Var: map[string]any{}} }

// Before adds a hook that runs before every request, static files included, after the current
// user is known: the place to fill c.Var. An error answers the request like a handler error.
func (a *App) Before(h HandlerFunc) {
	a.mustNotStart()
	a.before = append(a.before, h)
}

// Handle registers h for a Go ServeMux pattern such as "GET /p/{slug}".
func (a *App) Handle(pattern string, h HandlerFunc) {
	a.mustNotStart()
	a.mux.Handle(pattern, a.wrap(h))
}

func (a *App) Get(path string, h HandlerFunc) { a.Handle("GET "+path, h) }

func (a *App) Post(path string, h HandlerFunc) { a.Handle("POST "+path, h) }

func (a *App) mustNotStart() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.started {
		panic("lux: register before Run")
	}
}

// Handler freezes registration and returns the app's handler, mounting the API, auth and static
// routes on first call.
func (a *App) Handler() http.Handler {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.handler != nil {
		return a.handler
	}
	a.started = true
	if a.users != nil {
		a.registerAuthActions()
	}
	a.mux.HandleFunc("GET /api", a.serveDocs)
	a.mux.HandleFunc("GET /api/{$}", a.serveDocs)
	a.mux.HandleFunc("GET /api/openapi.json", a.serveOpenAPI)
	a.mux.Handle("POST /api/{model}/{action}", a.wrap(a.serveAction))
	a.mux.Handle("/api/", a.wrap(a.serveAPINotFound))
	a.mux.Handle("GET "+a.Config.Auth.Path, a.wrap(a.serveAuthCog))
	if a.Config.Static != "" {
		// "GET /" would conflict with the method-less "/api/"; app routes stay more specific.
		files := http.FileServer(http.Dir(a.Config.Static))
		a.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			files.ServeHTTP(w, r)
		})
	}
	a.handler = http.HandlerFunc(a.serve)
	return a.handler
}

type ctxKey struct{}

// serve recovers panics, resolves the current user and logs the request.
func (a *App) serve(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w}
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			slog.Error("panic", "method", r.Method, "path", r.URL.Path, "panic", p)
			if !sw.wrote {
				http.Error(sw, "internal error", http.StatusInternalServerError)
			}
		}
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.code(), "ms", time.Since(start).Milliseconds())
	}()
	c := &Ctx{App: a, W: sw, R: r, Var: map[string]any{"current_user": nil}}
	r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, c))
	c.R = r
	if !a.resolveUser(c) {
		return
	}
	for _, h := range a.before {
		if err := h(c); err != nil {
			writeError(c, err)
			return
		}
	}
	a.mux.ServeHTTP(sw, r)
}

// wrap adapts a HandlerFunc: *Error becomes its status and message, any other error a 500.
func (a *App) wrap(h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := r.Context().Value(ctxKey{}).(*Ctx)
		if !ok {
			c = &Ctx{App: a, W: w, Var: map[string]any{}}
		}
		c.R = r
		if err := h(c); err != nil {
			writeError(c, err)
		}
	})
}

// writeError answers with err: the JSON envelope under /api/, plain text elsewhere. An *Error
// keeps its status and message; anything else is a logged 500.
func writeError(c *Ctx, err error) {
	if strings.HasPrefix(c.R.URL.Path, "/api/") {
		writeEnvelopeError(c.W, err)
		return
	}
	var e *Error
	if errors.As(err, &e) {
		http.Error(c.W, e.Message, e.Status)
		return
	}
	slog.Error("handler", "method", c.R.Method, "path", c.R.URL.Path, "err", err)
	http.Error(c.W, "internal error", http.StatusInternalServerError)
}

// Migrate creates missing tables, columns and indexes for every registered model.
func (a *App) Migrate(ctx context.Context) error {
	for _, s := range a.models {
		if err := migrate(ctx, a.pool, s); err != nil {
			return fmt.Errorf("lux: migrate %s: %w", s.table, err)
		}
	}
	return nil
}

// Run migrates (when db.migrate), listens for cache invalidations and serves until SIGINT or
// SIGTERM, then shuts down gracefully.
func (a *App) Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer a.pool.Close()
	if a.Config.DB.Migrate {
		if err := a.Migrate(ctx); err != nil {
			return err
		}
	}
	srv := &http.Server{Addr: a.Config.Listen, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	listenCtx, stopListen := context.WithCancel(ctx)
	defer stopListen()
	go a.Listen(listenCtx)

	errc := make(chan error, 1)
	go func() {
		slog.Info("lux: listening", "addr", a.Config.Listen, "env", a.Config.Env, "host", a.Config.Host)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	slog.Info("lux: shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) code() int {
	if !w.wrote {
		return http.StatusOK
	}
	return w.status
}
