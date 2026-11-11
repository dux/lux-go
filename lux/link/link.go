// Package link has host and URL helpers for building links and checking the ones users send.
package link

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/dux/lux-go/lux/text"
)

// BareHost is the host of a domain or host:port, trimmed and lowercased, without the port.
func BareHost(domain string) string {
	h, _, _ := strings.Cut(text.Lower(domain), ":")
	return h
}

// InDomains: host is one of domains or a subdomain of one.
func InDomains(host string, domains []string) bool {
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// SplitHost is host as (subdomain, registrable domain): the last two labels are the domain,
// "localhost" alone is one, and an IPv4 address has no subdomain.
func SplitHost(host string) (string, string) {
	parts := strings.Split(strings.ToLower(host), ".")
	if _, err := strconv.Atoi(parts[len(parts)-1]); err == nil {
		return "", host
	}
	n := 2
	if parts[len(parts)-1] == "localhost" {
		n = 1
	}
	if n > len(parts) {
		n = len(parts)
	}
	return strings.Join(parts[:len(parts)-n], "."), strings.Join(parts[len(parts)-n:], ".")
}

// HostPort is host, with ":port" when port is not 0.
func HostPort(host string, port int) string {
	if port == 0 {
		return host
	}
	return host + ":" + strconv.Itoa(port)
}

// Port is the explicit port of a URL or host:port, 0 without one.
func Port(target string) int {
	if !strings.Contains(target, "://") {
		target = "//" + target
	}
	u, err := url.Parse(target)
	if err != nil {
		return 0
	}
	p, _ := strconv.Atoi(u.Port())
	return p
}

// SafePath is value (trimmed) when it is a path on this site to redirect to, else "": no
// scheme, host, protocol-relative "//" or backslash.
func SafePath(value string) string {
	path := strings.TrimSpace(value)
	if path == "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.Contains(path, `\`) {
		return ""
	}
	u, err := url.Parse(path)
	if err != nil || u.Host != "" || u.Scheme != "" {
		return ""
	}
	return path
}

// EscapeForm is Rack::Utils.escape (URI.encode_www_form_component): letters, digits and *-._
// stay, a space is "+", every other byte %XX.
func EscapeForm(s string) string {
	var b strings.Builder
	for i := range len(s) {
		ch := s[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '*', ch == '-', ch == '.', ch == '_':
			b.WriteByte(ch)
		case ch == ' ':
			b.WriteByte('+')
		default:
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

// EscapeURIComponent is url.QueryEscape with a space as %20 (Ruby's CGI.escapeURIComponent).
func EscapeURIComponent(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// WithQuery is base with the non-blank pairs appended in order, form-escaped (EscapeForm),
// after "?" or, when base has a query already, "&".
func WithQuery(base string, pairs ...[2]string) string {
	var b strings.Builder
	b.WriteString(base)
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	for _, kv := range pairs {
		if strings.TrimSpace(kv[1]) == "" {
			continue
		}
		b.WriteString(sep)
		b.WriteString(EscapeForm(kv[0]))
		b.WriteByte('=')
		b.WriteString(EscapeForm(kv[1]))
		sep = "&"
	}
	return b.String()
}

// FirstValues is the first value of each key.
func FirstValues(values url.Values) map[string]string {
	out := map[string]string{}
	for k, v := range values {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}
