package lux

import (
	"regexp"
	"strings"
	"testing"
)

var scriptNonce = regexp.MustCompile(`<script nonce="([^"]+)">`)

// One nonce per request: the header the app builds from c.CSPNonce, the layout's
// {{cspNonce $}} and the page's :javascript all carry it; the next request gets another.
func TestCSPNonce(t *testing.T) {
	views := writeViews(t, map[string]string{
		"layouts/main.html": `<head><script nonce="{{cspNonce $}}">window.a = 1</script></head>{{.Content}}`,
		"main/page.haml":    "%p hi\n:javascript\n  window.b = 2",
	})
	app := newApp(t, nil, func(a *App) {
		a.Config.Views = views
		a.Get("/p", func(c *Ctx) error {
			if AsSystem(c).CSPNonce() != c.CSPNonce() {
				t.Error("a copy of c has another nonce")
			}
			c.W.Header().Set("Content-Security-Policy", "script-src 'nonce-"+c.CSPNonce()+"'")
			return c.Render("main/page")
		})
	})

	seen := map[string]bool{}
	for range 2 {
		rec := get(app, "/p", "")
		nonce := strings.TrimSuffix(strings.TrimPrefix(rec.Header().Get("Content-Security-Policy"), "script-src 'nonce-"), "'")
		if len(nonce) < 22 || strings.ContainsAny(nonce, "'\" ;") {
			t.Fatalf("nonce %q", nonce)
		}
		got := scriptNonce.FindAllStringSubmatch(rec.Body.String(), -1)
		if rec.Code != 200 || len(got) != 2 || got[0][1] != nonce || got[1][1] != nonce {
			t.Errorf("page %d %q, want both scripts with nonce %q", rec.Code, rec.Body, nonce)
		}
		if seen[nonce] {
			t.Errorf("nonce %q repeated across requests", nonce)
		}
		seen[nonce] = true
	}
}

func TestCSPNonceNeedsPageData(t *testing.T) {
	if _, err := cspNonce("x"); err == nil || !strings.Contains(err.Error(), "cspNonce needs the page data ($)") {
		t.Errorf("err = %v", err)
	}
}
