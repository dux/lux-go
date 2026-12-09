package text

import (
	"slices"
	"testing"
)

func TestInt(t *testing.T) {
	for s, want := range map[string]int{"42": 42, " 42px": 42, "-3": -3, "+7": 7, "x1": 0, "": 0, "-": 0, "600 ": 600} {
		if got := Int(s); got != want {
			t.Errorf("Int(%q) = %d, want %d", s, got, want)
		}
	}
}

func TestSplitList(t *testing.T) {
	if got := SplitList([]string{" a.com, b.com\nc.com", "a.com\t,, ", "d.com\r"}); !slices.Equal(got, []string{"a.com", "b.com", "c.com", "d.com"}) {
		t.Errorf("SplitList = %q", got)
	}
	if got := SplitList(nil); got == nil || len(got) != 0 {
		t.Errorf("SplitList(nil) = %#v", got)
	}
}

func TestEmail(t *testing.T) {
	if got := NormalizeEmail(" Ana @Example.COM\t"); got != "ana@example.com" {
		t.Errorf("NormalizeEmail = %q", got)
	}
	for _, ok := range []string{"ana@example.com", "first.last@sub.example.co", "o'brien_1-x@example.com", "plus+tag@example.com", "a@b.io"} {
		if !PlainEmail(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{
		`"ceo@victim.com"<me@evil.com>`, `"ceo@victim.com" <me@evil.com>`, `CEO <me@evil.com>`, `<me@evil.com>`,
		`me@evil.com (ceo@victim.com)`, `me(ceo@victim.com)@evil.com`, `"me"@evil.com`, `"a b"@example.com`,
		`me @evil.com`, "me@evil.com\n", `me@evil.com,you@evil.com`, `me@[127.0.0.1]`, `ana@exämple.com`, `ánä@example.com`,
		`a..b@example.com`, `nope`, `@example.com`,
	} {
		if PlainEmail(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSlug(t *testing.T) {
	for s, want := range map[string]string{"GTA 5: Online": "gta-5-online", "  --Half-Life 2!! ": "half-life-2", "Pokémon": "pok-mon", "日本": ""} {
		if got := Slug(s); got != want {
			t.Errorf("Slug(%q) = %q, want %q", s, got, want)
		}
	}
}
