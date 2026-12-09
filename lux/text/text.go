// Package text has small string helpers for user input and display.
package text

import (
	"net/mail"
	"strconv"
	"strings"
)

// Lower is s trimmed and lowercased.
func Lower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// FirstNonEmpty is the first of vals that is not blank, "" when all are.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// Cut is s cut to at most n characters.
func Cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Slug is s lowercased, every run of characters other than a-z and 0-9 as one "-", none at the
// ends: "GTA 5: Online" is "gta-5-online".
func Slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		} else {
			dash = true
		}
	}
	return b.String()
}

// Truncate is s cut to at most n characters plus "..." when it was longer (Ruby's String#trim).
func Truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// SplitList is the entries of in split on commas and whitespace, without blanks and
// duplicates, in first-seen order; never nil.
func SplitList(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range in {
		for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' || r == '\r' }) {
			if !seen[part] {
				seen[part] = true
				out = append(out, part)
			}
		}
	}
	return out
}

// NormalizeEmail is s lowercased with all whitespace removed (Lux::Type::EmailType's coercion).
func NormalizeEmail(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), "")
}

// PlainEmail: s is one bare ASCII addr-spec, the exact address net/mail parses from it. A
// display name, comment, quoting or whitespace would let the address mail goes to differ from
// the string stored.
func PlainEmail(s string) bool {
	for _, r := range s {
		if r <= ' ' || r > '~' || strings.ContainsRune(`"<>()[]\,;:`, r) {
			return false
		}
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s
}

// Int is the integer s (trimmed) starts with, 0 when it starts with none (Ruby's String#to_i):
// "42px" is 42, "-3" is -3, "x1" is 0.
func Int(s string) int {
	s = strings.TrimSpace(s)
	end := 0
	if end < len(s) && (s[end] == '-' || s[end] == '+') {
		end++
	}
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	n, _ := strconv.Atoi(s[:end])
	return n
}
