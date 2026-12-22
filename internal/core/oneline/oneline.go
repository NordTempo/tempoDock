// Package oneline makes one line of text that came from outside.
package oneline

import (
	"strings"
	"unicode"
)

// Clean is s without control characters, line breaks among them, cut to
// limit characters.
func Clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}

// First is the first line of a message, such as a commit's, cleaned.
func First(msg string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(msg), "\n")
	return Clean(line, 200)
}
