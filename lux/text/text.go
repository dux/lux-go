// Package text has small string helpers for user input and display.
package text

import "strings"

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

// Truncate is s cut to at most n characters plus "..." when it was longer (Ruby's String#trim).
func Truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}
