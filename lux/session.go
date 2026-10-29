package lux

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
)

// Session is the request's session: a JSON map sealed (AES-256-GCM) into the one cookie named
// by auth.cookie, which also carries the login and the CSRF token. Changes go out as Set-Cookie
// when the response starts, or when the handler ends without writing anything.
type Session struct {
	values  map[string]json.RawMessage
	cookie  bool // the request carried the cookie, valid or not
	changed bool
}

// sealed is what the session cookie seals.
type sealed struct {
	Exp    int64                      `json:"e"`
	Values map[string]json.RawMessage `json:"v"`
}

// sessionUser is the login, under session key "_user".
type sessionUser struct {
	Ref string `json:"ref"`
	Ver int64  `json:"ver"` // the user's session_version at login
}

// Session is the request's session; on a context from App.NewCtx it lives in memory only.
func (c *Ctx) Session() *Session {
	if c.sess == nil {
		c.sess = &Session{}
	}
	return c.sess
}

// Get decodes the value at key into out; false when it is missing or does not decode.
func (s *Session) Get(key string, out any) bool {
	raw, ok := s.values[key]
	return ok && json.Unmarshal(raw, out) == nil
}

// GetString is the string at key, "" when missing.
func (s *Session) GetString(key string) string {
	var v string
	s.Get(key, &v)
	return v
}

// Set stores v as JSON; it panics when v does not marshal.
func (s *Session) Set(key string, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("lux: Session.Set %q: %v", key, err))
	}
	if s.values == nil {
		s.values = map[string]json.RawMessage{}
	}
	s.values[key] = raw
	s.changed = true
}

func (s *Session) Delete(key string) {
	if _, ok := s.values[key]; ok {
		delete(s.values, key)
		s.changed = true
	}
}

// Clear empties the session; the cookie is deleted.
func (s *Session) Clear() {
	if len(s.values) > 0 || s.cookie {
		s.values = nil
		s.changed = true
	}
}

// sessionAEAD is the session cookie cipher, keyed by HKDF-SHA256 from secret.
func sessionAEAD(secret string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, "session", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// openSession reads the first session cookie that unseals: with auth.cookie_domain a browser may
// also send an older host-only one. A tampered, expired or unreadable one counts as empty.
func (a *App) openSession(r *http.Request) *Session {
	s := &Session{}
	size := a.aead.NonceSize()
	for _, cookie := range r.CookiesNamed(a.Config.Auth.Cookie) {
		s.cookie = true
		box, err := base64.RawURLEncoding.DecodeString(cookie.Value)
		if err != nil || len(box) < size {
			continue
		}
		payload, err := a.aead.Open(nil, box[:size], box[size:], nil)
		var p sealed
		if err != nil || json.Unmarshal(payload, &p) != nil || p.Exp <= time.Now().Unix() {
			continue
		}
		s.values = p.Values
		break
	}
	return s
}

// writeSession sets the session cookie when the session changed: sealed for auth.session_ttl,
// or deleted when the session is empty. On a host under auth.cookie_domain the cookie is set
// for that domain and an older host-only one is deleted, which would otherwise keep a stale
// session; any other host (a custom domain) gets a host-only cookie, which browsers accept.
func (a *App) writeSession(w http.ResponseWriter, r *http.Request, s *Session) {
	if !s.changed {
		return
	}
	s.changed = false
	cfg := a.Config.Auth
	domain := cookieDomainFor(r.Host, cfg.CookieDomain)
	cookie := &http.Cookie{Name: cfg.Cookie, Path: "/", Domain: domain, HttpOnly: true, Secure: Scheme(r) == "https", SameSite: http.SameSiteLaxMode}
	if len(s.values) == 0 {
		if !s.cookie {
			return
		}
		cookie.MaxAge = -1
	} else {
		value, err := a.seal(sealed{Exp: time.Now().Add(cfg.SessionTTL).Unix(), Values: s.values})
		if err != nil {
			slog.Error("lux: write session", "err", err)
			return
		}
		cookie.Value, cookie.MaxAge = value, int(cfg.SessionTTL.Seconds())
	}
	http.SetCookie(w, cookie)
	if domain != "" {
		hostOnly := *cookie
		hostOnly.Domain, hostOnly.Value, hostOnly.MaxAge = "", "", -1
		http.SetCookie(w, &hostOnly)
	}
}

// cookieDomainFor is domain when host is it or one of its subdomains, else "" (host-only).
func cookieDomainFor(host, domain string) string {
	domain = strings.TrimPrefix(strings.ToLower(domain), ".")
	if domain == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	if host == domain || strings.HasSuffix(host, "."+domain) {
		return domain
	}
	return ""
}

// seal is base64url(nonce + AES-GCM(json(p))).
func (a *App) seal(p sealed) (string, error) {
	payload, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.aead.NonceSize(), a.aead.NonceSize()+len(payload)+a.aead.Overhead())
	_, _ = rand.Read(nonce)
	return base64.RawURLEncoding.EncodeToString(a.aead.Seal(nonce, nonce, payload, nil)), nil
}
