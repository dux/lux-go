package lux

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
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
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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

const (
	stateCookie     = "lux_auth_state"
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
//	SessionVersion int `db:"session_version" lux:"readonly"`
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
		panic(fmt.Sprintf(`lux: UseUsers: %s needs a readonly integer session_version field: SessionVersion int `+"`"+`db:"session_version" lux:"readonly"`+"`", s.typ.Name()))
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

// Login sets the session cookie for user, signed with its current session_version.
func (c *Ctx) Login(user Model) error {
	us := c.App.users
	if us == nil || c.App.schemaFor(user) != us.s {
		panic("lux: Login needs the UseUsers model")
	}
	cfg := c.App.Config
	exp := time.Now().Add(cfg.Auth.SessionTTL)
	ref := user.record().Ref
	value, err := c.App.signValue("lux-session", session{Ref: ref, Ver: us.sessionVersion(user), Exp: exp.Unix()})
	if err != nil {
		return err
	}
	http.SetCookie(c.W, &http.Cookie{Name: cfg.Auth.Cookie, Value: value, Path: "/", Expires: exp, MaxAge: int(cfg.Auth.SessionTTL.Seconds()), HttpOnly: true, Secure: Scheme(c.R) == "https", SameSite: http.SameSiteLaxMode})
	c.userRef, c.user = ref, user
	return nil
}

// Logout clears this browser's session cookie.
func (c *Ctx) Logout() {
	clearCookie(c.W, c.R, c.App.Config.Auth.Cookie)
	c.userRef, c.user = "", nil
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
	sql := fmt.Sprintf("UPDATE %s SET session_version = session_version + 1, updated_at = $2 WHERE ref = $1", pgx.Identifier{us.s.table}.Sanitize())
	if err := c.write(us.s, ref, sql, []any{ref, now()}, false); err != nil {
		return err
	}
	c.changed(us.s.name, ref, nil)
	c.Logout()
	return nil
}

type session struct {
	Ref string `json:"ref"`
	Ver int64  `json:"ver"`
	Exp int64  `json:"exp"`
}

type challenge struct {
	State string `json:"state"`
	Dest  string `json:"dest"`
	To    string `json:"to"`
	Exp   int64  `json:"exp"`
}

func clearCookie(w http.ResponseWriter, r *http.Request, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Path: "/", MaxAge: -1, HttpOnly: true, Secure: Scheme(r) == "https", SameSite: http.SameSiteLaxMode})
}

func (a *App) mac(purpose, value string) []byte {
	key := hmac.New(sha256.New, []byte(a.Config.Secret))
	key.Write([]byte(purpose))
	m := hmac.New(sha256.New, key.Sum(nil))
	m.Write([]byte(value))
	return m.Sum(nil)
}

// signValue is base64url(json(v)) + "." + base64url(hmac), keyed per purpose.
func (a *App) signValue(purpose string, v any) (string, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + base64.RawURLEncoding.EncodeToString(a.mac(purpose, encoded)), nil
}

func (a *App) readSigned(purpose, value string, v any) bool {
	encoded, sig, ok := strings.Cut(value, ".")
	if !ok {
		return false
	}
	actual, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(actual, a.mac(purpose, encoded)) {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	return err == nil && json.Unmarshal(payload, v) == nil
}

// session is the payload of a valid, unexpired session cookie.
func (a *App) session(r *http.Request) (session, bool) {
	cookie, err := r.Cookie(a.Config.Auth.Cookie)
	if err != nil {
		return session{}, false
	}
	var s session
	if !a.readSigned("lux-session", cookie.Value, &s) || s.Ref == "" || s.Exp <= time.Now().Unix() {
		return session{}, false
	}
	return s, true
}

// resolveUser sets the request's user: dev impersonation from loopback, then the session cookie.
// It returns false when it answered the request itself.
func (a *App) resolveUser(c *Ctx) bool {
	if a.users == nil {
		return true
	}
	r := c.R
	if a.Config.Dev() && isLoopback(r.RemoteAddr) {
		if who, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			u, err := a.lookupUser(c.Context(), strings.TrimSpace(who))
			if err != nil || u == nil {
				if strings.HasPrefix(r.URL.Path, "/api/") {
					writeEnvelopeError(c.W, Unauthorized(fmt.Sprintf("unknown user %q", who)))
				} else {
					http.Error(c.W, "unknown user", http.StatusUnauthorized)
				}
				return false
			}
			c.userRef, c.user = u.record().Ref, u
			return true
		}
		if who := r.URL.Query().Get("uref"); who != "" && r.Method == http.MethodGet {
			u, err := a.lookupUser(c.Context(), who)
			if err != nil || u == nil {
				http.Error(c.W, "unknown user", http.StatusNotFound)
				return false
			}
			if err := c.Login(u); err != nil {
				http.Error(c.W, "internal error", http.StatusInternalServerError)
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
	sess, ok := a.session(r)
	if !ok {
		return true
	}
	u, err := a.cachedRow(c.Context(), a.users.s, sess.Ref)
	if err != nil {
		slog.Error("lux: load session user", "ref", sess.Ref, "err", err)
		return true
	}
	if u == nil || a.users.sessionVersion(u) != sess.Ver {
		clearCookie(c.W, r, a.Config.Auth.Cookie) // user gone or logged out everywhere
		return true
	}
	c.userRef, c.user = sess.Ref, u
	return true
}

func (a *App) lookupUser(ctx context.Context, who string) (Model, error) {
	return loadOne(ctx, a, a.pool, a.users.s, "lower(email) = lower($1) OR ref = $1", who)
}

func isLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (a *App) trustedHost(host string) bool {
	if len(a.Config.Auth.Hosts) > 0 {
		return contains(a.Config.Auth.Hosts, host)
	}
	u, err := url.Parse(a.Config.Host)
	if err != nil {
		return false
	}
	own := strings.ToLower(u.Hostname())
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

func (a *App) challenges(r *http.Request) []challenge {
	var list []challenge
	if cookie, err := r.Cookie(stateCookie); err == nil {
		a.readSigned("lux-auth-state", cookie.Value, &list)
	}
	now := time.Now().Unix()
	live := list[:0]
	for _, ch := range list {
		if ch.Exp > now {
			live = append(live, ch)
		}
	}
	return live
}

func (a *App) setChallenges(c *Ctx, list []challenge) error {
	if len(list) == 0 {
		clearCookie(c.W, c.R, stateCookie)
		return nil
	}
	value, err := a.signValue("lux-auth-state", list)
	if err != nil {
		return err
	}
	http.SetCookie(c.W, &http.Cookie{Name: stateCookie, Value: value, Path: "/", MaxAge: int(stateTTL.Seconds()), HttpOnly: true, Secure: Scheme(c.R) == "https", SameSite: http.SameSiteLaxMode})
	return nil
}

func (a *App) authStart(c *Ctx) error {
	r := c.R
	dest, err := Destination(r.Host, Scheme(r), a.trustedHost)
	if err != nil {
		return &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "invalid authentication destination"}
	}
	state, err := randomToken()
	if err != nil {
		return err
	}
	list := append(a.challenges(r), challenge{
		State: state,
		Dest:  dest,
		To:    SafeRedirect(r.URL.Query().Get("redirect_to"), a.Config.Auth.Path),
		Exp:   time.Now().Add(stateTTL).Unix(),
	})
	if len(list) > maxChallenges {
		list = list[len(list)-maxChallenges:]
	}
	if err := a.setChallenges(c, list); err != nil {
		return err
	}
	login := url.URL{Scheme: "https", Host: a.Config.Auth.Realm, Path: dest, RawQuery: url.Values{"state": {state}}.Encode()}
	return c.Redirect(login.String())
}

func (a *App) authFinish(c *Ctx) error {
	r := c.R
	state, callback := r.URL.Query().Get("state"), r.URL.Query().Get("callback")
	list := a.challenges(r)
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
	if err := a.setChallenges(c, append(list[:at:at], list[at+1:]...)); err != nil {
		return err
	}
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
	exchangeURL := url.URL{Scheme: "https", Host: realm, Path: dest, RawQuery: url.Values{"user": {callback}}.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, exchangeURL.String(), nil)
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

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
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

// SafeRedirect keeps a post-sign-in target on the same site: a local path that is not the auth
// endpoint itself, else "/".
func SafeRedirect(target, authPath string) string {
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.Contains(target, "\\") || strings.HasPrefix(target, authPath) {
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

func (a *App) registerAuthActions() {
	a.addAction(&action{
		Spec: Spec{Name: "auth/me", Summary: "The logged-in user (full export), or null for guests.", Public: true},
		call: func(c *Ctx, _ map[string]json.RawMessage) (any, error) {
			u := c.currentUser()
			if u == nil {
				return nil, nil
			}
			return c.ExportFull(u), nil
		},
	})
	a.addAction(&action{
		Spec: Spec{Name: "auth/logout", Summary: "Clears this browser's session cookie.", Public: true},
		call: func(c *Ctx, _ map[string]json.RawMessage) (any, error) {
			c.Logout()
			return nil, nil
		},
	})
	a.addAction(&action{
		Spec: Spec{Name: "auth/logout_all", Summary: "Logs the current user out on every device, this one included."},
		call: func(c *Ctx, _ map[string]json.RawMessage) (any, error) {
			return nil, c.LogoutAll()
		},
	})
}
