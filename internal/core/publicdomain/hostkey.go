package publicdomain

import (
	"crypto/rand"
	"strings"
)

// Generated hostnames (ADR 0087) are a readable prefix and a random part,
// web-shop-staging-k7m2q9x.<base>, so nobody finds another org's service,
// preview, status page or dashboard by guessing its names. The random
// part is fixed once made: the hostname is stored (domains, sites) or its
// key is (status_pages.address_key).

const (
	// RandomLen is how long the random part is.
	RandomLen = 7
	// RandomTries is how many random parts to try before giving up on
	// finding a hostname that is free.
	RandomTries = 8
)

// NewRandom makes the random part of a generated hostname.
func NewRandom() string { return strings.ToLower(rand.Text()[:RandomLen]) }

// Label is a generated hostname's first label: prefix, cut to fit, and the
// random part.
func Label(prefix, random string) string {
	prefix = strings.Trim(prefix[:min(len(prefix), 63-1-len(random))], "-")
	if prefix == "" {
		return random
	}
	return prefix + "-" + random
}
