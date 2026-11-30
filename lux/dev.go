package lux

import (
	_ "embed"
	"io"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"
)

// The dev menu: lux/dev.js, which development pages load, opened with cmd/ctrl + right click. It
// asks the /lux/dev/ endpoints for the templates of a request, the users to log in as and the
// verbose log switch. serve answers them ahead of the session and the app's hooks, so a login
// wall never stands in front of them, and only from loopback.
const (
	devHeader     = "X-Lux-Dev" // the request id of every development response
	devJSPath     = "/lux/dev.js"
	devPrefix     = "/lux/dev/"
	maxDevRecords = 200
	maxDevUsers   = 20
)

//go:embed dev.js
var devJS []byte

// devMenu: the dev menu runs in development, not in tests.
func (a *App) devMenu() bool { return a.Config.Env == "development" }

// devRecord is one finished request as the dev menu and bin/app profile show it.
type devRecord struct {
	ID      string         `json:"id"`
	Method  string         `json:"method"`
	Path    string         `json:"path"`
	Status  int            `json:"status"`
	MS      float64        `json:"ms"`
	User    string         `json:"user"` // the email of the request's user, "" for a guest
	Views   []devView      `json:"views"`
	SQL     int            `json:"sql"`
	SQLMS   float64        `json:"sql_ms"`
	Groups  []devGroup     `json:"groups"` // the SQL by shape, the most time first
	Cache   []devCacheStat `json:"cache"`
	Queries []devQuery     `json:"queries"` // every query in run order
}

type devView struct {
	File  string  `json:"file"`
	MS    float64 `json:"ms"`
	Count int     `json:"count"`
}

type devQuery struct {
	SQL    string   `json:"sql"`
	MS     float64  `json:"ms"`
	Rows   int64    `json:"rows"`
	At     string   `json:"at"`
	Fill   string   `json:"fill,omitempty"`
	Error  string   `json:"error,omitempty"`
	Labels []string `json:"labels"` // the labels of its shape's group
}

// devRecords keeps the last maxDevRecords requests that rendered a view or ran SQL.
type devRecords struct {
	mu    sync.Mutex
	byID  map[string]*devRecord
	order []string
}

func (s *devRecords) put(rec *devRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID == nil {
		s.byID = map[string]*devRecord{}
	}
	if len(s.order) == maxDevRecords {
		delete(s.byID, s.order[0])
		s.order = s.order[1:]
	}
	s.byID[rec.ID] = rec
	s.order = append(s.order, rec.ID)
}

func (s *devRecords) get(id string) *devRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byID[id]
}

// startDev gives a request its debugLog when the dev menu, a profile (bin/app profile) or the
// verbose log needs it.
func (a *App) startDev(c *Ctx, r *http.Request) {
	_, profiled := r.Context().Value(profileKey{}).(*devRecord)
	menu := a.devMenu()
	if !menu && !profiled && !a.Debug() {
		return
	}
	c.dbg = &debugLog{print: a.Debug()}
	if menu || profiled {
		c.dbg.id = newRef()
		c.W.Header().Set(devHeader, c.dbg.id)
	}
}

// finishDev prints the request's lines when the verbose log is on, keeps its record for the dev
// menu and hands it to a profile.
func (a *App) finishDev(c *Ctx, r *http.Request, status int, took time.Duration) {
	rec := &devRecord{ID: c.dbg.id, Method: r.Method, Path: r.URL.RequestURI(), Status: status, MS: ms(took)}
	if u := c.currentUser(); u != nil {
		rec.User = reflect.ValueOf(u).Elem().FieldByIndex(a.users.s.byColumn["email"].index).String()
	}
	lines, lookups := c.dbg.finish()
	for _, l := range lines {
		if l.kind == "sql" {
			rec.SQL++
			rec.SQLMS += ms(l.dur)
			continue
		}
		rec.Views = append(rec.Views, devView{File: l.text, MS: ms(l.dur), Count: l.count})
	}
	if rec.ID == "" {
		return
	}
	rec.Groups, rec.Queries = buildSQL(lines)
	rec.Cache = buildCacheStats(lookups)
	if out, ok := r.Context().Value(profileKey{}).(*devRecord); ok {
		*out = *rec
	}
	if rec.SQL > 0 || len(rec.Views) > 0 {
		a.devRecs.put(rec)
	}
}

// devInject loads the dev menu on a page: its script before </body>, with the request id and the
// CSP nonce. Fragments without a body (dialogs, XHR) are left as they are.
func devInject(c *Ctx, html string) string {
	i := strings.LastIndex(html, "</body>")
	if i < 0 {
		return html
	}
	tag := `<script src="` + devJSPath + `" nonce="` + c.CSPNonce() + `" data-request="` + c.dbg.id + `" defer></script>`
	return html[:i] + tag + html[i:]
}

// serveDev answers the dev menu's paths and reports whether the path was one.
func (a *App) serveDev(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if path != devJSPath && !strings.HasPrefix(path, devPrefix) {
		return false
	}
	c := &Ctx{App: a, W: w, R: r, Var: map[string]any{}}
	if ip, _ := c.edge(); !ip.IsLoopback() {
		http.NotFound(w, r)
		return true
	}
	get := r.Method == http.MethodGet
	switch {
	case path == devJSPath && get:
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(devJS)
	case path == devPrefix+"debug":
		a.serveDevDebug(c)
	case strings.HasPrefix(path, devPrefix+"requests/") && get:
		rec := a.devRecs.get(strings.TrimPrefix(path, devPrefix+"requests/"))
		if rec == nil {
			http.Error(w, "request not kept", http.StatusNotFound)
			return true
		}
		if format := r.URL.Query().Get("format"); format == "md" || format == "text" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, devReport{devRecord: rec}.text(format == "md"))
			return true
		}
		root, _ := os.Getwd()
		_ = c.OK(map[string]any{"root": root, "request": rec})
	case path == devPrefix+"users" && get:
		a.serveDevUsers(c)
	case path == devPrefix+"logout" && get:
		s := a.openSession(r)
		s.Clear()
		a.writeSession(w, r, s)
		to := r.URL.Query().Get("to")
		if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.HasPrefix(to, `/\`) {
			to = "/"
		}
		http.Redirect(w, r, to, http.StatusFound)
	default:
		http.NotFound(w, r)
	}
	return true
}

// serveDevDebug is the verbose log switch: GET answers {"on": bool}, POST sets it from ?on=1|0,
// or flips it without ?on.
func (a *App) serveDevDebug(c *Ctx) {
	w, r := c.W, c.R
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		on := !a.Debug()
		if v := r.URL.Query().Get("on"); v != "" {
			var err error
			if on, err = strconv.ParseBool(v); err != nil {
				http.Error(w, "on must be 1 or 0", http.StatusBadRequest)
				return
			}
		}
		a.SetDebug(on)
		slog.Info("lux: verbose log", "on", on)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	_ = c.OK(map[string]bool{"on": a.Debug()})
}

type devUser struct {
	Ref   string `bun:"ref" json:"ref"`
	Email string `bun:"email" json:"email"`
	Name  string `bun:"name" json:"name"`
}

// serveDevUsers lists the users to log in as, recently updated first: ?q= matches the email or
// the name (when the user model has one). Without UseUsers the list is empty.
func (a *App) serveDevUsers(c *Ctx) {
	users := []devUser{}
	if a.users != nil {
		_, hasName := a.users.s.byColumn["name"]
		name, where, args := bun.Safe("''"), "TRUE", []any{}
		if hasName {
			name = bun.Safe("coalesce(name::text, '')")
		}
		if q := strings.TrimSpace(c.R.URL.Query().Get("q")); q != "" {
			like := "%" + q + "%"
			where, args = "email ILIKE ?", append(args, like)
			if hasName {
				where, args = where+" OR name ILIKE ?", append(args, like)
			}
		}
		query := "SELECT ref, email, ? AS name FROM ? WHERE " + where + " ORDER BY updated_at DESC NULLS LAST LIMIT " + strconv.Itoa(maxDevUsers)
		args = append([]any{name, bun.Ident(a.users.s.table)}, args...)
		if err := a.db.NewRaw(query, args...).Scan(c.Context(), &users); err != nil {
			http.Error(c.W, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	_ = c.OK(users)
}
