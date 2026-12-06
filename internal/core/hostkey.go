package core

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
	hostKeyLen = 7

	hostKeyTries = 8
)

func newHostKey() string { return strings.ToLower(rand.Text()[:hostKeyLen]) }

func hostLabel(prefix, key string) string {
	prefix = strings.Trim(prefix[:min(len(prefix), 63-1-len(key))], "-")
	if prefix == "" {
		return key
	}
	return prefix + "-" + key
}
