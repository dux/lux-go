package lux

import (
	"crypto/subtle"
	"mime"
	"net/http"
	"strings"
)

const csrfKey = "_csrf"

// maxFormBody caps the form body the CSRF check parses for a _csrf field; a bigger one fails
// the check, so large uploads send the X-CSRF-Token header.
const maxFormBody = 32 << 20

// CSRFExempt turns the CSRF check off for request paths starting with prefix, for endpoints that
// other sites post to, such as a SAML assertion consumer.
func (a *App) CSRFExempt(prefix string) {
	a.mustNotStart()
	a.csrfExempt = append(a.csrfExempt, prefix)
}

// CSRF is the session's CSRF token, created on first use; Login rotates it. Pages put it in
// <meta name="csrf-token">, forms in a _csrf field.
func (c *Ctx) CSRF() string {
	s := c.Session()
	token := s.GetString(csrfKey)
	if token == "" {
		token = randomToken()
		s.Set(csrfKey, token)
	}
	return token
}

// checkCSRF refuses a write request that carries the session cookie without the session's CSRF
// token in the X-CSRF-Token header or a _csrf form field. Requests with an Authorization: Bearer
// header (never logged in from the cookie, see resolveUser) and exempt paths are not checked.
func (a *App) checkCSRF(c *Ctx) error {
	r := c.R
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	if _, ok := c.Bearer(); !c.sess.cookie || ok {
		return nil
	}
	for _, prefix := range a.csrfExempt {
		if strings.HasPrefix(r.URL.Path, prefix) {
			return nil
		}
	}
	got := r.Header.Get("X-CSRF-Token")
	if got == "" {
		// only form bodies are parsed, so a JSON body stays unread for the handler
		ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if ct == "application/x-www-form-urlencoded" || ct == "multipart/form-data" {
			r.Body = http.MaxBytesReader(c.W, r.Body, maxFormBody)
			got = r.PostFormValue(csrfKey)
		}
	}
	want := c.sess.GetString(csrfKey)
	if want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return &Error{Status: http.StatusForbidden, Code: "csrf", Message: "missing or invalid CSRF token; reload the page"}
	}
	return nil
}
