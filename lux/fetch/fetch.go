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
	// 64:ff9b::/96 NAT64 maps IPv4 behind it; 2002::/16 6to4 embeds one
	return !(ip[0] == 0x00 && ip[1] == 0x64 && ip[2] == 0xff && ip[3] == 0x9b) && !(ip[0] == 0x20 && ip[1] == 0x02)
}

// dialer refuses non-public addresses on the resolved IP the socket is about to use, so a DNS
// answer that changes between check and connect cannot reach the internal network.
var dialer = &net.Dialer{
	Timeout: 5 * time.Second,
	Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if !PublicAddr(net.ParseIP(host)) {
			return ErrBlocked
		}
		return nil
	},
}

var client = &http.Client{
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

func checkURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("fetch: only http and https URLs, got %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return errors.New("fetch: URL has no host")
	}
	return nil
}

// Get downloads a user-supplied URL: http(s) only, public addresses only (checked at dial time,
// redirects included), at most 3 redirects, 15s overall and maxBytes of body.
func Get(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	if err := checkURL(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch: %s answered %d", u.Host, res.StatusCode)
	}
	if res.ContentLength > maxBytes {
		return nil, fmt.Errorf("fetch: body over %d bytes", maxBytes)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("fetch: body over %d bytes", maxBytes)
	}
	return body, nil
}
