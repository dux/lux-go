package lux

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	neturl "net/url"
	"strings"
)

// Ctx is one request (or one job, see App.NewCtx) and the user it runs as.
type Ctx struct {
	App *App
	W   http.ResponseWriter
	R   *http.Request

	// Var holds per-request values for handlers, policies and templates; it is never nil and is
	// shared by the copies AsSystem, AsUser and Tx make. lux sets "current_user" (nil for
	// guests); app.Before hooks fill the rest.
	Var map[string]any

	ctx        context.Context // used when R is nil
	userRef    string
	user       Model // loaded lazily from userRef when nil
	system     bool
	devUser    bool           // the user came from the dev Bearer impersonation or a CLI --as (resolveUser)
	tx         *txState       // set inside lux.Tx
	sess       *Session       // shared by copies; set per request, in memory for NewCtx
	locale     string         // from the URL prefix or the session; "" = Config.Locale.Default
	apiResults map[string]any // the api template func's results by action and params
	group      *Group         // the group claiming the request host (App.hostGroup)
	dbg        *debugLog      // the request's views and SQL while the verbose log is on
	incl       *included      // shared by copies; what the exports name through Includes (short.go)
	job        *jobRun        // the job c runs: c.Logf writes to the job log (job_log.go)
}

// setUser makes u the request's user, also as Var["current_user"].
func (c *Ctx) setUser(ref string, u Model) {
	c.userRef, c.user = ref, u
	c.Var["current_user"] = u
}

func (c *Ctx) Context() context.Context {
	if c.R != nil {
		return c.R.Context()
	}
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func (c *Ctx) Param(name string) string { return c.R.PathValue(name) }

// Subdomain is the request host in front of Config.Host's hostname: "acme" on
// acme.lvh.me:3000, "" on the root host or a host outside it.
func (c *Ctx) Subdomain() string {
	sub, _ := c.hostSub()
	return sub
}

// hostSub splits the request host against Config.Host's hostname: sub is the part in front of
// it ("" on that host itself or outside it), own whether the host is that host or under it.
func (c *Ctx) hostSub() (sub string, own bool) {
	host := c.R.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	base := c.App.baseHost()
	if host == base {
		return "", true
	}
	if sub, own = strings.CutSuffix(host, "."+base); !own {
		return "", false
	}
	return sub, true
}

// UserRef is the current user's ref, "" for guests.
func (c *Ctx) UserRef() string { return c.userRef }

// JSON answers v as JSON (MarshalJSON).
func (c *Ctx) JSON(status int, v any) error {
	body, err := MarshalJSON(v)
	if err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.W.WriteHeader(status)
	_, err = c.W.Write(body)
	return err
}

// OK answers 200 with the API's success envelope {"ok":true,"data":data}, plus "include" when
// data's exports named objects through Includes, for a plain route that speaks the API's format
// (an upload, a webhook).
func (c *Ctx) OK(data any) error {
	include, err := c.Included()
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, envelope{OK: true, Data: data, Include: include})
}

// MarshalJSON is json.Marshal without HTML escaping (<, > and & stay as they are), as every lux
// JSON response writes it.
func MarshalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func (c *Ctx) Text(status int, s string) error {
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.W.WriteHeader(status)
	_, err := c.W.Write([]byte(s))
	return err
}

// Redirect answers 302 Found. To an XHR (fez pjax, Fez.req) a redirect to another origin answers
// 409 Conflict with the Location instead: the XHR would follow a 302 itself and fail on the other
// origin's CORS, while fez reads the Location of a non-200 and navigates the browser there.
func (c *Ctx) Redirect(url string) error {
	status := http.StatusFound
	if c.R.Header.Get("X-Requested-With") == "XMLHttpRequest" && offOrigin(c.R, url) {
		status = http.StatusConflict
	}
	http.Redirect(c.W, c.R, url, status)
	return nil
}

// offOrigin is true when target is an absolute URL on another host than the request's.
func offOrigin(r *http.Request, target string) bool {
	u, err := neturl.Parse(target)
	return err == nil && u.Host != "" && !strings.EqualFold(u.Host, r.Host)
}

// AsSystem returns a copy of c that skips policy checks: auth callbacks, seeds, jobs.
func AsSystem(c *Ctx) *Ctx {
	cp := *c
	cp.system = true
	return &cp
}

// System is true for a context made by AsSystem: one that skips policies, so code that narrows
// a query by the viewer (a Scope) knows to keep every row.
func (c *Ctx) System() bool { return c.system }

// AsUser returns a copy of c acting as user, for jobs and seeds; it sets no cookie (see Login).
func AsUser(c *Ctx, user Model) *Ctx {
	cp := *c
	cp.userRef, cp.user = user.record().Ref, user
	return &cp
}

// WithLocale returns a copy of c that translates and renders in lang, for a job that writes to
// someone in their language.
func WithLocale(c *Ctx, lang string) *Ctx {
	cp := *c
	cp.locale = lang
	return &cp
}
