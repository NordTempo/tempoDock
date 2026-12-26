package publicdomain

import (
	"crypto/rand"
	"strings"
)

const (
	randomLen = 7
	// RandomTries is how many random parts to try before giving up on
	// finding a hostname that is free.
	RandomTries = 8
)

// NewRandomPart makes the random part of a generated hostname.
func NewRandomPart() string { return strings.ToLower(rand.Text()[:randomLen]) }

// Label is a generated hostname's first label: prefix, cut so that the label
// has at most 63 characters, a dash and the random part. It is the random
// part alone when nothing is left of prefix.
func Label(prefix, random string) string {
	prefix = strings.Trim(prefix[:min(len(prefix), 63-1-len(random))], "-")
	if prefix == "" {
		return random
	}
	return prefix + "-" + random
}
