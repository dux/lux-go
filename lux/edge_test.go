package lux

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIPAndCountry(t *testing.T) {
	cf := map[string]string{"CF-Connecting-IP": "198.51.100.7", "CF-IPCountry": "hr"}
	for _, tc := range []struct {
		name, peer, realIP string
		cf                 map[string]string
		ip, country        string
	}{
		{"remote peer ignores headers", "203.0.113.5:4000", "172.68.1.1", cf, "203.0.113.5", ""},
		{"loopback, no proxy headers", "127.0.0.1:4000", "", nil, "127.0.0.1", ""},
		{"loopback, X-Real-IP", "127.0.0.1:4000", "192.0.2.10", nil, "192.0.2.10", ""},
		{"loopback, CF headers from outside Cloudflare", "127.0.0.1:4000", "192.0.2.10", cf, "192.0.2.10", ""},
		{"loopback, via Cloudflare", "127.0.0.1:4000", "172.68.1.1", cf, "198.51.100.7", "HR"},
		{"loopback, via Cloudflare IPv6", "[::1]:4000", "2606:4700::1", map[string]string{"CF-Connecting-IP": "2001:db8::1", "CF-IPCountry": "XX"}, "2001:db8::1", ""},
		{"loopback, Cloudflare without client header", "127.0.0.1:4000", "104.16.0.1", map[string]string{"CF-IPCountry": "DE"}, "104.16.0.1", "DE"},
		{"loopback, garbage X-Real-IP", "127.0.0.1:4000", "nope", cf, "127.0.0.1", ""},
		{"loopback, Tor country", "127.0.0.1:4000", "172.68.1.1", map[string]string{"CF-Connecting-IP": "198.51.100.7", "CF-IPCountry": "T1"}, "198.51.100.7", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.peer
			if tc.realIP != "" {
				req.Header.Set("X-Real-IP", tc.realIP)
			}
			for k, v := range tc.cf {
				req.Header.Set(k, v)
			}
			c := &Ctx{R: req}
			if ip, country := c.IP(), c.Country(); ip != tc.ip || country != tc.country {
				t.Errorf("IP, Country = %q, %q; want %q, %q", ip, country, tc.ip, tc.country)
			}
		})
	}
	if ip, country := (&Ctx{}).IP(), (&Ctx{}).Country(); ip != "" || country != "" {
		t.Errorf("outside a request: %q, %q", ip, country)
	}
}
