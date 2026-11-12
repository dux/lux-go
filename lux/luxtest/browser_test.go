package luxtest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// The server sets a cookie for .lvh.me on the first visit and answers POSTs with what it got.
func testServer(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+CSRFPath, func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sess", Value: "s1", Domain: "lvh.me", Path: "/"})
		_, _ = io.WriteString(w, "tok-"+r.Host)
	})
	mux.HandleFunc("GET /go", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/landed", http.StatusFound)
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		cookie, _ := r.Cookie("sess")
		sess := ""
		if cookie != nil {
			sess = cookie.Value
		}
		_ = r.ParseForm()
		_, _ = io.WriteString(w, r.Host+"|"+sess+"|"+r.Header.Get("X-CSRF-Token")+"|"+r.PostForm.Get("_csrf")+"|"+r.PostForm.Get("a")+"|"+r.Header.Get("X-Test"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestBrowser(t *testing.T) {
	b := NewBrowser(t, testServer(t))
	b.Header.Set("X-Test", "h")

	// any host reaches the server, with that host; the form carries the host's token
	if got := b.Post("http://app.lvh.me:3000/save", url.Values{"a": {"1"}}).Body; got != "app.lvh.me:3000|s1||tok-app.lvh.me:3000|1|h" {
		t.Errorf("Post = %q", got)
	}
	// the lvh.me cookie follows to another subdomain; an API call sends the header
	if got := b.API("auth.lvh.me:3000", "user/me", `{}`).Body; got != "auth.lvh.me:3000|s1|tok-auth.lvh.me:3000|||h" {
		t.Errorf("API = %q", got)
	}
	res := b.Get("http://app.lvh.me:3000/go")
	if res.Status != http.StatusFound || res.Location != "/landed" {
		t.Errorf("redirect followed: %d %q", res.Status, res.Location)
	}
}
