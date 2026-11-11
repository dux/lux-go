package lux

import (
	"net/netip"
	"strings"
)

// IP is the client's address, "" outside a request (App.NewCtx). lux runs behind a reverse proxy
// (dboss) on loopback: when the TCP peer is loopback, X-Real-IP names the client, unless that
// address is Cloudflare's, then CF-Connecting-IP does. Any other peer is the client itself and
// its headers are ignored.
func (c *Ctx) IP() string {
	ip, _ := c.edge()
	if !ip.IsValid() {
		return ""
	}
	return ip.String()
}

// Country is the client's upper-case ISO 3166-1 alpha-2 country from CF-IPCountry, "" outside a
// request, when the request did not come through Cloudflare (see IP) or Cloudflare does not know
// it.
func (c *Ctx) Country() string {
	_, country := c.edge()
	return country
}

func (c *Ctx) edge() (netip.Addr, string) {
	if c.R == nil {
		return netip.Addr{}, ""
	}
	peer := parseAddr(c.R.RemoteAddr)
	if !peer.IsLoopback() {
		return peer, ""
	}
	ip := parseAddr(c.R.Header.Get("X-Real-IP"))
	if !ip.IsValid() {
		return peer, ""
	}
	if !fromCloudflare(ip) {
		return ip, ""
	}
	if client := parseAddr(c.R.Header.Get("CF-Connecting-IP")); client.IsValid() {
		ip = client
	}
	return ip, countryCode(c.R.Header.Get("CF-IPCountry"))
}

// parseAddr reads an address with or without a port; the zero Addr when it does not parse.
func parseAddr(s string) netip.Addr {
	s = strings.TrimSpace(s)
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap()
	}
	addr, _ := netip.ParseAddr(s)
	return addr.Unmap()
}

// countryCode keeps two ASCII letters, upper-cased; Cloudflare's XX (unknown) and T1 (Tor) are "".
func countryCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) != 2 || s[0] < 'A' || s[0] > 'Z' || s[1] < 'A' || s[1] > 'Z' || s == "XX" {
		return ""
	}
	return s
}

func fromCloudflare(addr netip.Addr) bool {
	for _, p := range cloudflareRanges {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// cloudflareRanges are Cloudflare's published edge ranges, https://www.cloudflare.com/ips/
// (checked 2026-10-28).
var cloudflareRanges = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range strings.Fields(`
		173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22 141.101.64.0/18
		108.162.192.0/18 190.93.240.0/20 188.114.96.0/20 197.234.240.0/22 198.41.128.0/17
		162.158.0.0/15 104.16.0.0/13 104.24.0.0/14 172.64.0.0/13 131.0.72.0/22
		2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32 2405:8100::/32
		2a06:98c0::/29 2c0f:f248::/32`) {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()
