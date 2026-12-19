// Package lux is a small web framework: AuthCog sign-in, Postgres models with auto-migrate,
// per-model policies, cached exporters and a POST-only JSON API with generated docs.
package lux

import (
	"context"
	"crypto/cipher"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dux/lux-go/lux/cache"
	"github.com/dux/lux-go/lux/locale"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

type HandlerFunc func(c *Ctx) error

type App struct {
	Config *Config
	// Exchange trades an AuthCog callback for the profile; tests replace it.
	Exchange func(ctx context.Context, realm, dest, callback string) (Profile, error)

	mux      *http.ServeMux
	pool     *pgxpool.Pool // LISTEN and DDL; queries go through db
	db       *bun.DB
	rows     *cache.LRU   // lux's row and export cache (RowCache)
	cache    *cache.Cache // the app cache (Cache)
	kv       *KV
	models   []*schema
	byName   map[string]*schema
	byType   map[reflect.Type]*schema
	actions  map[string]*action
	routes   []route // every registered pattern, for bin/app lux routes
	users    *userSource
	debug    atomic.Bool // the verbose log (Debug)
	devRecs  devRecords  // the dev menu's recent requests
	before   []HandlerFunc
	groups   map[string]*Group // Group
	bySub    map[string]*Group // Subdomain claims by name
	anySub   *Group            // Subdomain("*")
	fallback *Group            // Default
	forms    formRegistry      // FormInput, FormOptions, FormRecordPath, FormLocation
	views    map[string]*view  // production only, filled by loadFiles
	funcs    template.FuncMap

	translations     *locale.Catalog // built by locales on first use
	translationsOnce sync.Once
	localePacks      sync.Map // "<topic>/<lang>" -> *localePack, production only
	loadOnce         sync.Once
	loadErr          error
	sentMail         sentMail                         // test mail (SentMail)
	streams          *streamHub                       // SessionChannels, Publish
	clock            atomic.Pointer[func() time.Time] // SetClock; nil = the real time
	warnedReads      sync.Map                         // lux.Cached names whose dependency warning is logged (deps.go)

	aead         cipher.AEAD // seals the session cookie
	csrfExempt   []string    // path prefixes
	secretParams []string    // lowercased query param names the exceptions log masks

	apiBefore []func(c *Ctx, name string, params APIParams) error // APIBefore hooks

	onMigrate, onSeed, onServe []Hook      // OnMigrate, OnSeed, OnServe
	migrations                 []Migration // Migrations, sorted by name

	jobs     map[string]*job // Job, by name
	jobOrder []string        // job names in registration order
	runner   atomic.Pointer[jobRunner]
	jobLog   jobLogFile // jobs.log

	mu      sync.Mutex
	started bool
	handler http.Handler
}

// New loads config/config.yaml into cfg and connects to the database.
func New(cfg interface{ luxConfig() *Config }) (*App, error) {
	if err := LoadConfig(cfg, "config/config.yaml"); err != nil {
		return nil, err
	}
	return NewWithConfig(cfg.luxConfig())
}

// NewWithConfig builds an app from a loaded config (LoadConfig), for an app that reads the file
// itself: the pool takes db.url, db.max_conns and db.statement_timeout.
func NewWithConfig(cfg *Config) (*App, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.DB.URL)
	if err != nil {
		return nil, fmt.Errorf("config: db.url: %w", err)
	}
	poolCfg.MaxConns = cfg.DB.MaxConns
	if cfg.DB.StatementTimeout > 0 {
		poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(cfg.DB.StatementTimeout.Milliseconds(), 10)
	}
	return NewWithPoolConfig(cfg, poolCfg)
}

// NewWithPoolConfig builds an app from a ready config and pool config, without reading a file.
// lux creates the pool, so every connection has TimeZone UTC (timestamp columns hold UTC) and
// scans timestamptz in UTC.
func NewWithPoolConfig(cfg *Config, poolCfg *pgxpool.Config) (*App, error) {
	poolCfg = poolCfg.Copy()
	poolCfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	next := poolCfg.AfterConnect
	poolCfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC}})
		if next != nil {
			return next(ctx, conn)
		}
		return nil
	}
	aead, err := sessionAEAD(cfg.Secret)
	if err != nil {
		return nil, err
	}
	appCache, err := newAppCache(cfg)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return nil, err
	}
	a := &App{
		Config:   cfg,
		Exchange: exchangeProfile,
		mux:      http.NewServeMux(),
		pool:     pool,
		db:       bun.NewDB(stdlib.OpenDBFromPool(pool), pgdialect.New()),
		rows:     cache.NewLRU(int64(cfg.Cache.MaxMB) << 20),
		cache:    appCache,
		byName:   map[string]*schema{},
		byType:   map[reflect.Type]*schema{},
		actions:  map[string]*action{},
		aead:     aead,
		streams:  newStreamHub(),
	}
	a.kv = &KV{pool: pool, now: a.Now}
	a.db = a.db.WithQueryHook(epochHook{cache: a.rows, reads: cfg.Env != "production"}).WithQueryHook(debugHook{a})
	a.initDebug()
	a.registerMailJob()
	return a, nil
}

// DB is the Bun database for queries outside a request; in a handler use c.DB, which follows
// lux.Tx.
func (a *App) DB() *bun.DB { return a.db }

// Close stops the job runner after the jobs in flight, then closes the database and the cache
// store; Run does it on shutdown.
func (a *App) Close() {
	a.endStreams()
	a.stopJobs()
	a.jobLog.close()
	_ = a.db.Close()
	a.pool.Close()
	a.closeAppCache()
}

// NewCtx is a guest context outside any request, for seeds and jobs; wrap it in AsSystem to skip
// policies.
func (a *App) NewCtx(ctx context.Context) *Ctx {
	return &Ctx{App: a, ctx: ctx, Var: map[string]any{}, sess: &Session{}, incl: &included{}}
}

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
	a.addRoute("", pattern, callerOutsideLux())
}

func (a *App) Get(path string, h HandlerFunc) { a.Handle("GET "+path, h) }

func (a *App) Post(path string, h HandlerFunc) { a.Handle("POST "+path, h) }

// Match registers h on path for each of methods, space separated: Match("GET POST", "/", h).
func (a *App) Match(methods, path string, h HandlerFunc) {
	for _, m := range strings.Fields(methods) {
		a.Handle(m+" "+path, h)
	}
}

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
	a.mountLux("GET /api", a.wrap(a.serveDocs))
	a.mountLux("GET /api/{$}", a.wrap(a.serveDocs))
	a.mountLux("GET /api/openapi.json", a.wrap(a.serveOpenAPI))
	a.mountLux("POST /api/{model}/{action}", a.wrap(a.serveAction))
	a.mountLux("/api/", a.wrap(a.serveAPINotFound))
	a.mountLux("GET "+streamPath, a.wrap(a.serveStream))
	if len(a.Config.Locale.Client) > 0 {
		a.mountLux("GET "+localePath+"{topic}/{file}", a.wrap(a.serveLocale))
	}
	if a.Config.Auth.Path != "" {
		a.mountLux("GET "+a.Config.Auth.Path, a.wrap(a.serveAuthCog))
	}
	if len(a.jobs) > 0 && a.Config.Jobs.Path != "" {
		a.registerJobViewer()
	}
	if a.Config.Static != "" {
		if a.groups != nil {
			panic("lux: static and route groups: the static catch-all would hide every group")
		}
		// "GET /" would conflict with the method-less "/api/"; app routes stay more specific.
		files := http.FileServer(http.Dir(a.Config.Static))
		a.mountLux("/", a.wrap(func(c *Ctx) error {
			if c.R.Method != http.MethodGet && c.R.Method != http.MethodHead {
				c.W.Header().Set("Allow", "GET, HEAD")
				return missError(c.R, http.StatusMethodNotAllowed, "GET, HEAD")
			}
			return serveMiss(c, files)
		}))
	}
	a.handler = http.HandlerFunc(a.serve)
	return a.handler
}

type ctxKey struct{}

// serve answers GET /healthcheck and, in development, the dev menu's paths, then recovers
// panics, loads the session, checks CSRF, resolves the current user and logs the request.
func (a *App) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthcheck" && (r.Method == http.MethodGet || r.Method == http.MethodHead) && !a.isolatedHost(r) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok")
		return
	}
	if a.devMenu() && a.serveDev(w, r) {
		return
	}
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w}
	c := &Ctx{App: a, W: sw, Var: map[string]any{"current_user": nil}, incl: &included{}}
	a.startDev(c, r)
	r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, c))
	c.R = r
	defer func() {
		// net/http removes the spill files of the request it passed in, not of this copy
		for _, req := range []*http.Request{r, c.R} {
			if req.MultipartForm != nil {
				_ = req.MultipartForm.RemoveAll()
			}
		}
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			a.fail(c, &panicError{value: p, frames: panicFrames()})
		}
		if !sw.wrote {
			sw.started(http.StatusOK) // the handler wrote nothing: the session still goes out
		}
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.code(), "ms", time.Since(start).Milliseconds())
		if c.dbg != nil {
			a.finishDev(c, r, sw.code(), time.Since(start))
		}
	}()
	c.sess = a.openSession(r)
	sw.onStart = func() { a.writeSession(w, r, c.sess) }
	a.detectLocale(c)
	if err := a.checkCSRF(c); err != nil {
		a.fail(c, err)
		return
	}
	if !a.resolveUser(c) {
		return
	}
	c.group = a.hostGroup(c)
	for _, h := range a.before {
		if err := h(c); err != nil {
			a.fail(c, err)
			return
		}
		if sw.wrote { // the hook answered (a redirect, a static file): no routing
			return
		}
	}
	a.route(c, sw)
}

// isolatedHost is true when an Isolated group claims r's host.
func (a *App) isolatedHost(r *http.Request) bool {
	g := a.hostGroup(&Ctx{App: a, R: r})
	return g != nil && g.isolated
}

// wrap adapts a HandlerFunc: a returned error goes to App.fail.
func (a *App) wrap(h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := r.Context().Value(ctxKey{}).(*Ctx)
		if !ok {
			c = &Ctx{App: a, W: w, Var: map[string]any{}, incl: &included{}}
		}
		c.R = r
		if err := h(c); err != nil {
			a.fail(c, err)
		}
	})
}

// serveMiss runs h, turning its 404 or 405 into an *Error for App.fail; any other answer goes
// through as is.
func serveMiss(c *Ctx, h http.Handler) error {
	mw := &missWriter{ResponseWriter: c.W}
	h.ServeHTTP(mw, c.R)
	if mw.missed == 0 {
		return nil
	}
	return missError(c.R, mw.missed, c.W.Header().Get("Allow"))
}

func missError(r *http.Request, status int, allow string) *Error {
	if status == http.StatusMethodNotAllowed {
		return &Error{Status: status, Code: "method_not_allowed", Message: fmt.Sprintf("%s is not allowed on %s; use %s", r.Method, r.URL.Path, allow)}
	}
	return NotFound("no page at " + r.URL.Path)
}

// missWriter passes a response through unless its status is 404 or 405; then it drops the body
// and records the status.
type missWriter struct {
	http.ResponseWriter
	missed int
}

func (w *missWriter) WriteHeader(code int) {
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		w.missed = code
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *missWriter) Write(b []byte) (int, error) {
	if w.missed != 0 {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// Migrate creates lux_kv (see KV) and lux_jobs (see Job), runs the Migrations, creates missing
// tables, columns and indexes for every registered model, then runs the OnMigrate steps.
func (a *App) Migrate(ctx context.Context) error {
	if err := migrateKV(ctx, a.pool); err != nil {
		return fmt.Errorf("lux: migrate lux_kv: %w", err)
	}
	if err := migrateJobs(ctx, a.pool); err != nil {
		return fmt.Errorf("lux: migrate lux_jobs: %w", err)
	}
	if err := a.runMigrations(ctx); err != nil {
		return err
	}
	for _, s := range a.models {
		if err := migrate(ctx, a.pool, s); err != nil {
			return fmt.Errorf("lux: migrate %s: %w", s.table, err)
		}
	}
	return a.runHooks(ctx, a.onMigrate)
}

// Server timeouts. The write deadline (which runs from the request headers to the end of the
// answer) stays short; a handler that needs longer, such as a slow upload, extends its own with
// http.NewResponseController(c.W), as the event stream does.
const (
	serverReadHeaderTimeout = 10 * time.Second
	serverReadTimeout       = 30 * time.Second // the whole request, body included
	serverWriteTimeout      = 60 * time.Second
	serverIdleTimeout       = 120 * time.Second // keep-alive between requests
)

// Run loads the views and locales in production, migrates (when db.migrate), runs the OnServe
// hooks, starts the job runner, listens for cache invalidations and serves until SIGINT or
// SIGTERM, then shuts down gracefully.
func (a *App) Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer a.Close()
	if !a.Config.Dev() {
		if err := a.loadFiles(); err != nil {
			return err
		}
	}
	if a.Config.DB.Migrate {
		if err := a.Migrate(ctx); err != nil {
			return err
		}
	}
	if err := a.runHooks(ctx, a.onServe); err != nil {
		return err
	}
	a.startJobs()
	srv := &http.Server{
		Addr:              a.Config.Listen,
		Handler:           a.Handler(),
		ReadHeaderTimeout: serverReadHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
	listenCtx, stopListen := context.WithCancel(ctx)
	defer stopListen()
	go a.Listen(listenCtx)
	srv.RegisterOnShutdown(a.endStreams) // open streams would hold Shutdown until its timeout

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

// statusWriter records the status and runs onStart (writing the session cookie) once, right
// before the response starts.
type statusWriter struct {
	http.ResponseWriter
	status  int
	wrote   bool
	onStart func()
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.started(code)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.started(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) started(code int) {
	w.status, w.wrote = code, true
	if w.onStart != nil {
		w.onStart()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) code() int {
	if !w.wrote {
		return http.StatusOK
	}
	return w.status
}
