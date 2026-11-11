// Package fetch downloads user-supplied URLs without letting them reach the internal network.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

const (
	timeout   = 15 * time.Second
	redirects = 3
)

// UserAgent is sent with every Get; apps set their own name at boot.
var UserAgent = "lux-go/1.0"

// ErrBlocked is a dial to an address PublicAddr refuses.
var ErrBlocked = errors.New("fetch: address not allowed")

// PublicAddr: ip is a routable unicast address, not loopback, private, link-local, CGNAT or
// otherwise reserved.
func PublicAddr(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0, v4[0] >= 240: // this network, reserved, broadcast
			return false
		case v4[0] == 100 && v4[1]&0xc0 == 64: // 100.64.0.0/10 carrier-grade NAT
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // 192.0.0.0/24 protocol assignments
			return false
		case v4[0] == 198 && v4[1]&0xfe == 18: // 198.18.0.0/15 benchmarking
			return false
		}
		return true
	}
	if len(ip) != net.IPv6len {
		return false
	}
	// Prefixes that embed or translate to an IPv4 address are refused outright, the embedded
	// address could be internal: ::/96 IPv4-compatible, ::ffff:0:0:0/96 SIIT, 64:ff9b::/96 and
	// 64:ff9b:1::/48 NAT64, 2002::/16 6to4, 2001::/32 Teredo.
	switch {
	case isZero(ip[:12]):
		return false
	case isZero(ip[:8]) && ip[8] == 0xff && ip[9] == 0xff && ip[10] == 0 && ip[11] == 0:
		return false
	case ip[0] == 0x00 && ip[1] == 0x64 && ip[2] == 0xff && ip[3] == 0x9b && (isZero(ip[4:12]) || ip[4] == 0 && ip[5] == 1):
		return false
	case ip[0] == 0x20 && ip[1] == 0x02:
		return false
	case ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0 && ip[3] == 0:
		return false
	}
	return true
}

func isZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// NewClient is an http.Client for user-supplied URLs that dials only addresses allow accepts,
// checked on the resolved IP the socket is about to use (a DNS answer that changes between
// check and connect cannot slip through), redirects included; a redirect must stay http(s) and
// at most 3 deep, 15s overall.
func NewClient(allow func(net.IP) bool) *http.Client {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if !allow(net.ParseIP(host)) {
				return ErrBlocked
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			MaxIdleConns:          10,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= redirects {
				return errors.New("fetch: too many redirects")
			}
			return checkURL(req.URL)
		},
	}
}

var client = NewClient(PublicAddr)

func checkURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("fetch: only http and https URLs, got %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return errors.New("fetch: URL has no host")
	}
	return nil
}

// Do sends req on client (a NewClient) and reads at most maxBytes of the answer, whatever its
// status; a longer body is an error. req must be http(s) with a host; it gets UserAgent unless it
// names its own. res.Body is read and closed.
func Do(client *http.Client, req *http.Request, maxBytes int64) (*http.Response, []byte, error) {
	if err := checkURL(req.URL); err != nil {
		return nil, nil, err
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", UserAgent)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	if res.ContentLength > maxBytes {
		return nil, nil, fmt.Errorf("fetch: body over %d bytes", maxBytes)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, nil, fmt.Errorf("fetch: body over %d bytes", maxBytes)
	}
	return res, body, nil
}

// Get downloads a user-supplied URL: http(s) only, public addresses only (checked at dial time,
// redirects included), at most 3 redirects, 15s overall and maxBytes of body.
func Get(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	res, body, err := Do(client, req, maxBytes)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch: %s answered %d", u.Host, res.StatusCode)
	}
	return body, nil
}
