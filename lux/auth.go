package lux

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dux/lux-go/lux/link"
	"github.com/uptrace/bun"
)

// Profile is what AuthCog returns for a signed-in user.
type Profile struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Avatar   string `json:"avatar"`
	Provider string `json:"provider"`
}

type userSource struct {
	s           *schema
	version     *field // session_version
	fromProfile func(c *Ctx, p Profile) (Model, error)
}

// sessionVersion is u's session_version: sessions signed with another one are logged out.
func (us *userSource) sessionVersion(u Model) int64 {
	return reflect.ValueOf(u).Elem().FieldByIndex(us.version.index).Int()
}

// email is u's email column.
func (us *userSource) email(u Model) string {
	return reflect.ValueOf(u).Elem().FieldByIndex(us.s.byColumn["email"].index).String()
}

// Admin is true when the current user's email is one of admin_emails, compared
// case-insensitively; false for guests.
func (c *Ctx) Admin() bool {
	u := c.currentUser()
	if u == nil {
		return false
	}
	email := c.App.users.email(u)
	return slices.ContainsFunc(c.App.Config.AdminEmails, func(e string) bool {
		return strings.EqualFold(strings.TrimSpace(e), email)
	})
}

const (
	userKey         = "_user" // session key of the login
	authKey         = "_auth" // session key of the pending sign-ins
	stateTTL        = 5 * time.Minute
	maxChallenges   = 4
	maxResponseSize = 1 << 20
)

// UseUsers makes T the user model and turns on sign-in. fromProfile runs as system after an
// AuthCog sign-in and returns the user to log in, typically found by email or created.
//
// T needs an email column and a readonly integer session_version column; changing
// session_version (c.LogoutAll does) logs the user out on every device.
//
//	SessionVersion int `bun:"session_version" lux:"readonly"`
func UseUsers[T any, PT interface {
	*T
	Model
}](app *App, fromProfile func(c *Ctx, p Profile) (PT, error)) {
	app.mustNotStart()
	s := schemaOf[T](app)
	if _, ok := s.byColumn["email"]; !ok {
		panic(fmt.Sprintf("lux: UseUsers: %s has no email column", s.name))
	}
	version, ok := s.byColumn["session_version"]
	if !ok || !version.readonly || !contains([]string{"bigint", "integer"}, version.sqlType) || !version.notNull {
		panic(fmt.Sprintf(`lux: UseUsers: %s needs a readonly integer session_version field: SessionVersion int `+"`"+`bun:"session_version" lux:"readonly"`+"`", s.typ.Name()))
	}
	app.users = &userSource{s: s, version: version, fromProfile: func(c *Ctx, p Profile) (Model, error) {
		u, err := fromProfile(c, p)
		if err != nil || u == nil {
			return nil, err
		}
		return u, nil
	}}
}

// CurrentUser is the logged-in user, nil for guests.
func CurrentUser[T any, PT interface {
	*T
	Model
}](c *Ctx) PT {
	u := c.currentUser()
	if u == nil {
		return nil
	}
	pt, ok := u.(PT)
	if !ok {
		panic(fmt.Sprintf("lux: CurrentUser[%s]: the user model is %s", reflect.TypeFor[T]().Name(), reflect.TypeOf(u).Elem().Name()))
	}
	return pt
}

func (c *Ctx) currentUser() Model {
	if c.userRef == "" || c.App.users == nil {
		return nil
	}
	if c.user == nil {
		u, err := c.App.cachedRow(c.Context(), c.App.users.s, c.userRef)
		if err != nil {
			slog.Error("lux: load current user", "ref", c.userRef, "err", err)
			return nil
		}
		c.user = u
	}
	return c.user
}

// Login logs user in on this browser: the session holds it with its current session_version, and
// the CSRF token rotates.
func (c *Ctx) Login(user Model) error {
	us := c.App.users
	if us == nil || c.App.schemaFor(user) != us.s {
		panic("lux: Login needs the UseUsers model")
	}
	ref := user.record().Ref
	s := c.Session()
	s.Set(userKey, sessionUser{Ref: ref, Ver: us.sessionVersion(user)})
	s.Set(csrfKey, randomToken())
	c.setUser(ref, user)
	return nil
}

// Logout clears this browser's session, the login and everything else in it.
func (c *Ctx) Logout() {
	c.Session().Clear()
	c.setUser("", nil)
}

// SetUser makes user the request's user without touching the session, for requests that
// authenticate themselves, such as an API key checked in app.Before.
func (c *Ctx) SetUser(user Model) {
	c.setUser(user.record().Ref, user)
}

// SessionUserRef is the ref the session cookie is logged in as, "" without a login. It differs
// from UserRef on a request that authenticated itself (SetUser, Bearer), where lux does not load
// the cookie's login.
func (c *Ctx) SessionUserRef() string {
	var login sessionUser
	c.Session().Get(userKey, &login)
	return login.Ref
}

// LogoutAll ends every session of the current user, on every device, by bumping its
// session_version.
func (c *Ctx) LogoutAll() error {
	us := c.App.users
	if us == nil || c.userRef == "" {
		return nil
	}
	ref := c.userRef
	// updated_at moves too, so an Update holding the old row fails instead of restoring the old
	// version
	_, err := c.write(us.s, ref, nil, Update, false, func(ctx context.Context, tx bun.Tx) (sql.Result, error) {
		return tx.NewUpdate().Table(us.s.table).
			Set("session_version = session_version + 1").Set("updated_at = ?", c.App.Now()).
			Where("ref = ?", ref).Exec(ctx)
	})
	if err != nil {
		return err
	}
	c.changed(us.s.name, ref, nil)
	c.Logout()
	return nil
}

type challenge struct {
	State string `json:"state"`
	Dest  string `json:"dest"`
	To    string `json:"to"`
	Exp   int64  `json:"exp"`
}

// resolveUser sets the request's user: dev impersonation from loopback, then the session login.
// A request with an Authorization: Bearer header is a guest unless impersonating: the app
// authenticates its token (c.SetUser), never the cookie, as such requests skip the CSRF check.
// It returns false when it answered the request itself.
func (a *App) resolveUser(c *Ctx) bool {
	if a.users == nil {
		return true
	}
	r := c.R
	if u, ok := r.Context().Value(cliUserKey{}).(Model); ok {
		// an in-process request of bin/app lux render or profile, never one from the network
		c.SetUser(u)
		c.devUser = true
		return true
	}
	who, isBearer := c.Bearer()
	if ip, _ := c.edge(); a.Config.Dev() && ip.IsLoopback() {
		if isBearer {
			u, err := a.lookupUser(c.Context(), who)
			if err != nil {
				a.fail(c, err)
				return false
			}
			if u == nil {
				return true // not a user: a token for the app to check (an API key), as in production
			}
			c.SetUser(u)
			c.devUser = true
			return true
		}
		if who := r.URL.Query().Get("uref"); who != "" && r.Method == http.MethodGet {
			u, err := a.lookupUser(c.Context(), who)
			if err == nil && u == nil {
				err = NotFound(fmt.Sprintf("unknown user %q", who))
			}
			if err != nil {
				a.fail(c, err)
				return false
			}
			if err := c.Login(u); err != nil {
				a.fail(c, err)
				return false
			}
			target := *r.URL
			q := target.Query()
			q.Del("uref")
			target.RawQuery = q.Encode()
			http.Redirect(c.W, r, target.RequestURI(), http.StatusFound)
			return false
		}
	}
	var login sessionUser
	if isBearer || !c.sess.Get(userKey, &login) || login.Ref == "" {
		return true
	}
	u, err := a.cachedRow(c.Context(), a.users.s, login.Ref)
	if err != nil {
		slog.Error("lux: load session user", "ref", login.Ref, "err", err)
		return true
	}
	if u == nil || a.users.sessionVersion(u) != login.Ver {
		c.sess.Clear() // user gone or logged out everywhere: as Logout
		return true
	}
	c.setUser(login.Ref, u)
	return true
}

// Bearer is the token of the request's Authorization: Bearer header, trimmed; ok is false without
// one, and outside a request.
func (c *Ctx) Bearer() (token string, ok bool) {
	if c.R == nil {
		return "", false
	}
	token, ok = strings.CutPrefix(c.R.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(token), ok
}

// Impersonated: the request's user is the dev impersonation, a loopback Bearer naming the user
// outside production, or the --as user of an in-process bin/app lux render or profile, so the app
// has no token of its own to check.
func (c *Ctx) Impersonated() bool { return c.devUser }

func (a *App) lookupUser(ctx context.Context, who string) (Model, error) {
	return loadOne(ctx, a.db, a.users.s, "lower(email) = lower(?) OR ref = ?", who, who)
}

// baseHost is Config.Host's lowercased hostname, "" if it doesn't parse.
func (a *App) baseHost() string {
	u, err := url.Parse(a.Config.Host)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func (a *App) trustedHost(host string) bool {
	if len(a.Config.Auth.Hosts) > 0 {
		return contains(a.Config.Auth.Hosts, host)
	}
	own := a.baseHost()
	return own != "" && (host == own || strings.HasSuffix(host, "."+own))
}

// serveAuthCog starts a sign-in, or finishes it when AuthCog sent the browser back with callback.
func (a *App) serveAuthCog(c *Ctx) error {
	if a.users == nil {
		return &Error{Status: http.StatusInternalServerError, Code: "internal", Message: "lux: UseUsers not configured"}
	}
	if c.R.URL.Query().Get("callback") == "" {
		return a.authStart(c)
	}
	return a.authFinish(c)
}

// challenges are the session's pending sign-ins that have not expired.
func challenges(c *Ctx) []challenge {
	var list []challenge
	c.Session().Get(authKey, &list)
	now := c.App.Now().Unix()
	live := list[:0]
	for _, ch := range list {
		if ch.Exp > now {
			live = append(live, ch)
		}
	}
	return live
}

func setChallenges(c *Ctx, list []challenge) {
	if len(list) == 0 {
		c.Session().Delete(authKey)
		return
	}
	c.Session().Set(authKey, list)
}

func (a *App) authStart(c *Ctx) error {
	r := c.R
	dest, err := Destination(r.Host, Scheme(r), a.trustedHost)
	if err != nil {
		return &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "invalid authentication destination"}
	}
	state := randomToken()
	list := append(challenges(c), challenge{
		State: state,
		Dest:  dest,
		To:    SafeRedirect(r.URL.Query().Get("redirect_to"), a.Config.Auth.Path),
		Exp:   a.Now().Add(stateTTL).Unix(),
	})
	if len(list) > maxChallenges {
		list = list[len(list)-maxChallenges:]
	}
	setChallenges(c, list)
	return c.Redirect(RealmURL(a.Config.Auth.Realm, dest, url.Values{"state": {state}}))
}

func (a *App) authFinish(c *Ctx) error {
	r := c.R
	state, callback := r.URL.Query().Get("state"), r.URL.Query().Get("callback")
	list := challenges(c)
	at := -1
	for i, ch := range list {
		if state != "" && subtle.ConstantTimeCompare([]byte(state), []byte(ch.State)) == 1 {
			at = i
		}
	}
	if at < 0 {
		return &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "invalid authentication callback"}
	}
	pending := list[at]
	setChallenges(c, append(list[:at:at], list[at+1:]...))
	dest, err := Destination(r.Host, Scheme(r), a.trustedHost)
	if err != nil || dest != pending.Dest {
		return &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "authentication destination changed"}
	}
	profile, err := a.Exchange(c.Context(), a.Config.Auth.Realm, pending.Dest, callback)
	if err != nil {
		slog.Error("lux: AuthCog exchange", "err", err)
		return Unauthorized("authentication failed")
	}
	profile.Email = strings.ToLower(strings.TrimSpace(profile.Email))
	u, err := a.users.fromProfile(AsSystem(c), profile)
	if err != nil {
		return err
	}
	if u == nil {
		return errors.New("lux: UseUsers fromProfile returned no user")
	}
	if err := c.Login(u); err != nil {
		return err
	}
	http.Redirect(c.W, r, pending.To, http.StatusSeeOther)
	return nil
}

var authClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func exchangeProfile(ctx context.Context, realm, dest, callback string) (Profile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, RealmURL(realm, dest, url.Values{"user": {callback}}), nil)
	if err != nil {
		return Profile{}, err
	}
	res, err := authClient.Do(req)
	if err != nil {
		return Profile{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxResponseSize))
		return Profile{}, fmt.Errorf("AuthCog returned %s", res.Status)
	}
	var p Profile
	if err := json.NewDecoder(io.LimitReader(res.Body, maxResponseSize)).Decode(&p); err != nil {
		return Profile{}, err
	}
	if p.Email == "" {
		return Profile{}, errors.New("AuthCog response has no email")
	}
	return p, nil
}

// RealmURL is path on the AuthCog realm: a bare host is https, a base URL such as
// http://auth.lvh.me:3000 keeps its scheme and port.
func RealmURL(realm, path string, query url.Values) string {
	u := url.URL{Scheme: "https", Host: realm, Path: path, RawQuery: query.Encode()}
	if base, err := url.Parse(realm); err == nil && base.Scheme != "" && base.Host != "" {
		u.Scheme, u.Host = base.Scheme, base.Host
	}
	return u.String()
}

// randomToken is 32 random bytes, base64url.
func randomToken() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf) // never fails; crypto/rand crashes the program instead
	return base64.RawURLEncoding.EncodeToString(buf)
}

// Destination is the AuthCog path that brings the browser back to where it started:
// /d:<host>, then /p:<port> when the port is not the scheme's default, then /s:http when the
// request was not https. It fails when trusted refuses the host.
func Destination(rawHost, scheme string, trusted func(string) bool) (string, error) {
	host, port := rawHost, ""
	if parsedHost, parsedPort, err := net.SplitHostPort(rawHost); err == nil {
		host, port = parsedHost, parsedPort
	} else if strings.Contains(rawHost, ":") {
		return "", errors.New("invalid host port")
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	// The host becomes a URL path segment, so nothing but hostname characters gets through.
	if host == "" || strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789.-") != "" || !trusted(host) {
		return "", errors.New("unexpected host")
	}
	dest := "/d:" + host
	if port != "" {
		if value, err := strconv.Atoi(port); err != nil || value < 1 || value > 65535 {
			return "", errors.New("invalid port")
		}
		if port != defaultPorts[scheme] {
			dest += "/p:" + port
		}
	}
	if scheme != "https" {
		dest += "/s:" + scheme
	}
	return dest, nil
}

var defaultPorts = map[string]string{"http": "80", "https": "443"}

// SafeRedirect keeps a post-sign-in target on the same site: a local path (link.SafePath: no
// "//", "\", scheme, host or control characters, which browsers drop to read "/\t/evil" as
// "//evil") that is not the auth endpoint itself, else "/".
func SafeRedirect(target, authPath string) string {
	target = link.SafePath(target)
	if target == "" || strings.HasPrefix(target, authPath) {
		return "/"
	}
	return target
}

// Scheme is the scheme the browser used: https over TLS, else the first X-Forwarded-Proto, else
// http.
func Scheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if proto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); proto == "https" || proto == "http" {
		return proto
	}
	return "http"
}

// registerAuthActions adds the built-in auth actions under every name the app has not taken: an
// app action of the same name (registered with API before the handler starts) replaces one.
func (a *App) registerAuthActions() {
	for _, act := range []*action{{
		Spec: Spec{Name: "auth/me", Summary: "The logged-in user (full export), or null for guests.", Public: true},
		call: func(c *Ctx, _ map[string]json.RawMessage) (any, error) {
			u := c.currentUser()
			if u == nil {
				return nil, nil
			}
			return Full(c, u)
		},
	}, {
		Spec: Spec{Name: "auth/logout", Summary: "Clears this browser's session: the login and everything else in it.", Public: true},
		call: func(c *Ctx, _ map[string]json.RawMessage) (any, error) {
			c.Logout()
			return nil, nil
		},
	}, {
		Spec: Spec{Name: "auth/logout_all", Summary: "Logs the current user out on every device, this one included."},
		call: func(c *Ctx, _ map[string]json.RawMessage) (any, error) {
			return nil, c.LogoutAll()
		},
	}} {
		if _, taken := a.actions[act.Name]; !taken {
			a.addAction(act)
		}
	}
}
