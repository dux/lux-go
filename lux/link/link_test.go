package link

import (
	"net/url"
	"testing"
)

func TestHosts(t *testing.T) {
	if got := BareHost(" App.Example.com:3000 "); got != "app.example.com" {
		t.Errorf("BareHost = %q", got)
	}
	for host, want := range map[string]bool{"example.com": true, "a.b.example.com": true, "badexample.com": false, "example.com.evil": false} {
		if InDomains(host, []string{"example.com"}) != want {
			t.Errorf("InDomains(%q) != %v", host, want)
		}
	}
	for host, want := range map[string][2]string{
		"acme.lvh.me": {"acme", "lvh.me"}, "a.b.example.com": {"a.b", "example.com"}, "example.com": {"", "example.com"},
		"app.localhost": {"app", "localhost"}, "10.0.0.1": {"", "10.0.0.1"}, "com": {"", "com"},
	} {
		if sub, domain := SplitHost(host); sub != want[0] || domain != want[1] {
			t.Errorf("SplitHost(%q) = %q, %q", host, sub, domain)
		}
	}
	if HostPort("lvh.me", 0) != "lvh.me" || HostPort("lvh.me", 3000) != "lvh.me:3000" {
		t.Error("HostPort")
	}
	for target, want := range map[string]int{"http://lvh.me:3000/x": 3000, "lvh.me:8080": 8080, "https://example.com": 0, "example.com": 0, "%": 0} {
		if got := Port(target); got != want {
			t.Errorf("Port(%q) = %d", target, got)
		}
	}
}

func TestSafePath(t *testing.T) {
	for p, want := range map[string]string{
		"/x?y=1": "/x?y=1", " /x ": "/x", "//evil.com": "", "https://evil.com": "", `/\evil.com`: "", "x": "", "": "",
	} {
		if got := SafePath(p); got != want {
			t.Errorf("SafePath(%q) = %q", p, got)
		}
	}
}

func TestEscape(t *testing.T) {
	if got := EscapeForm("a b*-._~/é"); got != "a+b*-._%7E%2F%C3%A9" {
		t.Errorf("EscapeForm = %q", got)
	}
	if got := EscapeURIComponent("Jane Doe+1"); got != "Jane%20Doe%2B1" {
		t.Errorf("EscapeURIComponent = %q", got)
	}
}

func TestWithQuery(t *testing.T) {
	if got := WithQuery("https://idp.example/auth?tenant=1", [2]string{"a", "x y"}, [2]string{"blank", " "}, [2]string{"b", "/"}); got != "https://idp.example/auth?tenant=1&a=x+y&b=%2F" {
		t.Errorf("WithQuery = %q", got)
	}
	if got := WithQuery("/x", [2]string{"blank", ""}, [2]string{"k", "v"}); got != "/x?k=v" {
		t.Errorf("WithQuery without a query = %q", got)
	}
}

func TestFirstValues(t *testing.T) {
	got := FirstValues(url.Values{"a": {"1", "2"}, "b": {}})
	if len(got) != 1 || got["a"] != "1" {
		t.Errorf("FirstValues = %v", got)
	}
}
