// Package crypt derives keys from the app secret, signs tokens and seals secrets at rest.
//
// Tokens are Lux::Utils::Crypt's format: an HS512 JWT over {"data": data[, "exp": unix]}.
// They are signed, not encrypted: the holder can read data. Secrets stored in the database are
// sealed instead (AES-256-GCM).
package crypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// ErrInvalid is any token or sealed value that does not verify: tampered, expired or keyed
// with another key.
var ErrInvalid = errors.New("invalid or expired token")

// DeriveKey is secret's 64-byte HKDF-SHA256 key for purpose; one secret keys every purpose
// without the keys revealing each other. Seal takes its first 32 bytes.
func DeriveKey(secret, purpose string) []byte {
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, purpose, 64)
	if err != nil {
		panic(err) // only for a length over 255*32
	}
	return key
}

// Sign is a token carrying data, valid for ttl (0 = no expiry).
func Sign(key []byte, data any, ttl time.Duration) (string, error) {
	claims := jwt.MapClaims{"data": data}
	if ttl != 0 {
		claims["exp"] = time.Now().Add(ttl).Unix()
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS512, claims)
	delete(token.Header, "typ") // ruby-jwt writes {"alg":"HS512"} only
	return token.SignedString(key)
}

// Verify checks token's signature (HS512 only) and exp, then decodes its data into out.
func Verify(key []byte, token string, out any) error {
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return key, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS512.Alg()}))
	if err != nil {
		return ErrInvalid
	}
	data, ok := claims["data"]
	if !ok {
		return ErrInvalid
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// SealPrefix versions sealed values: "v1:" + base64url(nonce || AES-256-GCM ciphertext).
const SealPrefix = "v1:"

// Seal encrypts and authenticates plain under a 32-byte key with a random nonce.
func Seal(key, plain []byte) (string, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return SealPrefix + base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, plain, nil)), nil
}

// Unseal is the plaintext of a Seal value, ErrInvalid for any other or tampered input.
func Unseal(key []byte, sealed string) ([]byte, error) {
	body, ok := strings.CutPrefix(sealed, SealPrefix)
	if !ok {
		return nil, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, ErrInvalid
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, ErrInvalid
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return nil, ErrInvalid
	}
	return plain, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// HMACSHA1 is the hex HMAC-SHA1 of s (Ruby's Crypt.sha1).
func HMACSHA1(key []byte, s string) string {
	m := hmac.New(sha1.New, key)
	m.Write([]byte(s))
	return hex.EncodeToString(m.Sum(nil))
}

// HMACSHA256 is the hex HMAC-SHA256 of s.
func HMACSHA256(key []byte, s string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return hex.EncodeToString(m.Sum(nil))
}

// SHA256Hex is the hex SHA-256 digest of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// SHA1Hex is the hex SHA-1 digest of s, for fingerprints and seeds, never for security.
func SHA1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}
