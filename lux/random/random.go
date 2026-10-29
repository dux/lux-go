// Package random makes crypto/rand strings: tokens, refs and secrets.
package random

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
)

// Alnum is the [A-Za-z0-9] alphabet.
const Alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// String is n chars from alphabet, uniformly.
func String(n int, alphabet string) string {
	out := make([]byte, n)
	buf := make([]byte, n*2)
	for i := 0; i < n; {
		_, _ = rand.Read(buf) // never fails; crypto/rand crashes the program instead
		for _, b := range buf {
			// reject the top of the byte range so every char is equally likely
			if int(b) >= 256-256%len(alphabet) {
				continue
			}
			out[i] = alphabet[int(b)%len(alphabet)]
			i++
			if i == n {
				break
			}
		}
	}
	return string(out)
}

// Hex is n random bytes as hex (Ruby's SecureRandom.hex(n)).
func Hex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// URLSafe is n random bytes as unpadded base64url (Ruby's SecureRandom.urlsafe_base64(n)).
func URLSafe(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
