package luxtest

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// CSRFPath is the route Browser.CSRF reads the session's token from. The app under test
// registers it in its tests:
//
//	app.Get(luxtest.CSRFPath, func(c *lux.Ctx) error { return c.Text(200, c.CSRF()) })
const CSRFPath = "/__csrf"

// Browser is an HTTP client with a cookie jar that reaches one test server whatever host a URL
// names (http://auth.lvh.me:3000/x), so host routing and cookie domains work as in a browser.
// It does not follow redirects.
type Browser struct {
	Header http.Header  // sent with every request
	Client *http.Client // its Jar holds the cookies

	t *testing.T
}

// NewBrowser is a browser with an empty cookie jar on srv.
func NewBrowser(t *testing.T, srv *httptest.Server) *Browser {
	jar, _ := cookiejar.New(nil)
	addr := srv.Listener.Addr().String()
	return &Browser{t: t, Header: http.Header{}, Client: &http.Client{
		Jar: jar,
		Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Response is an answer with its body read.
type Response struct {
	Status   int
	Body     string
	Header   http.Header
	Location string
}

// Do sends req with the browser's headers and cookies; a transport error fails the test.
func (b *Browser) Do(req *http.Request) Response {
	b.t.Helper()
	for k, v := range b.Header {
		req.Header[k] = v
	}
	res, err := b.Client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return Response{Status: res.StatusCode, Body: string(body), Header: res.Header, Location: res.Header.Get("Location")}
}

func (b *Browser) Get(rawURL string) Response {
	b.t.Helper()
	return b.Do(b.request(http.MethodGet, rawURL, ""))
}

// CSRF is the session's CSRF token on the host of rawURL (CSRFPath).
func (b *Browser) CSRF(rawURL string) string {
	b.t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.Get(u.Scheme + "://" + u.Host + CSRFPath).Body
}

// Post sends an urlencoded form with the session's CSRF token.
func (b *Browser) Post(rawURL string, form url.Values) Response {
	b.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("_csrf", b.CSRF(rawURL))
	req := b.request(http.MethodPost, rawURL, form.Encode())
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.Do(req)
}

// API calls POST /api/<name> on host with a JSON body and the CSRF header.
func (b *Browser) API(host, name, body string) Response {
	b.t.Helper()
	base := "http://" + host
	req := b.request(http.MethodPost, base+"/api/"+name, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", b.CSRF(base))
	return b.Do(req)
}

func (b *Browser) request(method, rawURL, body string) *http.Request {
	b.t.Helper()
	req, err := http.NewRequest(method, rawURL, strings.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	return req
}
