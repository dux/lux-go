package fetch

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "1.1.1.1": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "::1": false,
		"::ffff:127.0.0.1": false, "fe80::1": false, "fd00::1": false, "224.0.0.1": false,
		"64:ff9b::7f00:1": false, "2002:7f00:1::": false, "2002:a00:1::": false,
		"::127.0.0.1": false, "::10.0.0.1": false, "::169.254.169.254": false,
		"64:ff9b::a00:1": false, "64:ff9b:1::a00:1": false, "64:ff9b:1:ffff::1": false,
		"::ffff:10.0.0.1": false, "::ffff:0:a00:1": false, "2001::1": false, "2001:0:4136:e378::1": false,
		"2001:4860:4860::8888": true, "64:ff9c::1": true,
	} {
		if got := PublicAddr(net.ParseIP(addr)); got != want {
			t.Errorf("PublicAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestGetRefusesInternal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("secret")) }))
	defer srv.Close()
	for _, u := range []string{srv.URL, "file:///etc/passwd", "ftp://example.com/x", "http://localhost:1/", "gopher://x"} {
		if _, err := Get(t.Context(), u, 1024); err == nil {
			t.Errorf("Get(%s) succeeded", u)
		}
	}
}
