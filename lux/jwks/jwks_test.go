package jwks

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"testing"
)

func b64u(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func ecKey(t *testing.T, kid string, pub *ecdsa.PublicKey) Key {
	pt, err := pub.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	size := (len(pt) - 1) / 2
	return Key{Kty: "EC", Kid: kid, Crv: "P-256", X: b64u(pt[1 : 1+size]), Y: b64u(pt[1+size:])}
}

func TestSigning(t *testing.T) {
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey := Key{Kty: "RSA", Kid: "r1", Use: "sig", N: b64u(rk.N.Bytes()), E: b64u(big.NewInt(int64(rk.E)).Bytes())}
	enc := rsaKey
	enc.Kid, enc.Use = "r2", "enc"
	offCurve := ecKey(t, "e2", &ek.PublicKey)
	offCurve.Y = b64u([]byte{1, 2, 3})
	doc, err := json.Marshal(Set{Keys: []Key{rsaKey, enc, ecKey(t, "e1", &ek.PublicKey), offCurve,
		{Kty: "EC", Kid: "e3", Crv: "P-192"}, {Kty: "oct", Kid: "o1"}}})
	if err != nil {
		t.Fatal(err)
	}
	var set Set
	if err := json.Unmarshal(doc, &set); err != nil {
		t.Fatal(err)
	}
	keys := set.Signing()
	if len(keys) != 2 {
		t.Fatalf("keys = %v", keys)
	}
	if pub, ok := keys["r1"].(*rsa.PublicKey); !ok || !pub.Equal(&rk.PublicKey) {
		t.Errorf("r1 = %v", keys["r1"])
	}
	if pub, ok := keys["e1"].(*ecdsa.PublicKey); !ok || !pub.Equal(&ek.PublicKey) {
		t.Errorf("e1 = %v", keys["e1"])
	}
	if _, err := offCurve.PublicKey(); err == nil {
		t.Error("a point off the curve parsed")
	}
}
