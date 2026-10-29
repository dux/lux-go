package crypt

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

// Made by Ruby's Lux::Utils::Crypt with rubyKey as the raw key.
const (
	rubyKey   = "4f1a8b9d2e3c5f7a9b1d3e5f7a9c1b3d5e7f9a1c3b5d7e9f1a3c5b7d9e1f3a5c4f1a8b9d2e3c5f7a9b1d3e5f7a9c1b3d5e7f9a1c3b5d7e9f1a3c5b7d9e1f3a5c"
	rubyData  = `{"client_id":"abc","magic_link":"1"}`
	rubyToken = "eyJhbGciOiJIUzUxMiJ9.eyJkYXRhIjoie1wiY2xpZW50X2lkXCI6XCJhYmNcIixcIm1hZ2ljX2xpbmtcIjpcIjFcIn0ifQ.xgCIDcJj4eFTtpBhTMG0CjyTRxTHHXqPqpsJJEBLWCmlRO8a0vecHxtsoUJ457jGD2RDqZ54XV95phN0ME7RQA"
	// expires 2100-01-01
	rubyTTLToken = "eyJhbGciOiJIUzUxMiJ9.eyJkYXRhIjoidXNlckBleGFtcGxlLmNvbSIsImV4cCI6NDEwMjQ0NDgwMH0.2T5tG3oVqcy9WPF4CeoLafLAMFcTo0vHvfXrtuZrFkNygwEZjLAtpA26UjTQuRBYdvG0nTreLnDZy0mEV_J6dw"
	// Crypt.sha1("set-password:a@b.co:")
	rubySHA1 = "6fe42ebbe95f9cc0fc5b0d92f0715111b378b638"
)

func TestRubyFormat(t *testing.T) {
	// HS512 is deterministic: same data and key, same bytes as ruby-jwt
	got, err := Sign([]byte(rubyKey), rubyData, 0)
	if err != nil || got != rubyToken {
		t.Fatalf("Sign differs from Ruby:\n got %s\nwant %s (%v)", got, rubyToken, err)
	}
	var email string
	if err := Verify([]byte(rubyKey), rubyTTLToken, &email); err != nil || email != "user@example.com" {
		t.Fatalf("Verify(ruby token) = %q, %v", email, err)
	}
	if got := HMACSHA1([]byte(rubyKey), "set-password:a@b.co:"); got != rubySHA1 {
		t.Fatalf("HMACSHA1 = %s, want %s", got, rubySHA1)
	}
}

func TestSignTTLAndTamper(t *testing.T) {
	key := DeriveKey("a secret that is long enough to be used here", "crypt")
	tok, err := Sign(key, map[string]string{"email": "a@b.co"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := Verify(key, tok, &out); err != nil || out["email"] != "a@b.co" {
		t.Fatalf("roundtrip = %v, %v", out, err)
	}
	expired, _ := Sign(key, "x", -time.Second)
	var s string
	if Verify(key, expired, &s) != ErrInvalid {
		t.Fatal("expired token verified")
	}
	if Verify(DeriveKey("another secret that is long enough to be used", "crypt"), tok, &out) != ErrInvalid {
		t.Fatal("token verified with a wrong key")
	}
	if Verify(DeriveKey("a secret that is long enough to be used here", "hmac"), tok, &out) != ErrInvalid {
		t.Fatal("token verified with another purpose's key")
	}
	parts := strings.Split(tok, ".")
	if Verify(key, parts[0]+"."+parts[1]+"x."+parts[2], &out) != ErrInvalid {
		t.Fatal("tampered token verified")
	}
}

func TestSeal(t *testing.T) {
	key := DeriveKey("a secret that is long enough to be used here", "provider")[:32]
	sealed, err := Seal(key, []byte("s3cret-value"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, SealPrefix) || strings.Contains(sealed, "s3cret") {
		t.Fatalf("not sealed: %q", sealed)
	}
	if again, _ := Seal(key, []byte("s3cret-value")); again == sealed {
		t.Fatal("Seal must use a random nonce")
	}
	if plain, err := Unseal(key, sealed); err != nil || string(plain) != "s3cret-value" {
		t.Fatalf("roundtrip = %q, %v", plain, err)
	}
	// flip one ciphertext byte: the tag check refuses it
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(sealed, SealPrefix))
	raw[len(raw)/2] ^= 1
	for name, v := range map[string]string{
		"tampered":    SealPrefix + base64.RawURLEncoding.EncodeToString(raw),
		"unversioned": strings.TrimPrefix(sealed, SealPrefix),
		"short":       SealPrefix + "AAAA",
	} {
		if _, err := Unseal(key, v); err != ErrInvalid {
			t.Errorf("%s value unsealed: %v", name, err)
		}
	}
	if _, err := Unseal(DeriveKey("another secret", "provider")[:32], sealed); err != ErrInvalid {
		t.Fatal("unsealed with another key")
	}
}
