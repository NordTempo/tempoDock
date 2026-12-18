// Package hostnames checks the public hostnames Dock serves: a domain
// someone adds, a name in an uploaded certificate.
package hostnames

import (
	"net/netip"
	"regexp"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
)

var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var numericRe = regexp.MustCompile(`^[0-9]+$`)

// IsLabel reports whether l is one lowercase DNS label: letters, digits
// and inner hyphens, at most 63 long.
func IsLabel(l string) bool { return labelRe.MatchString(l) }

// Normalize lowercases h, drops a trailing dot and checks that it is a
// public hostname like app.example.com. Its error is a validation error
// that says what is wrong.
func Normalize(h string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	if _, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		return "", invalid("%q is an IP address; domains must be hostnames like app.example.com", h)
	}
	labels := strings.Split(h, ".")
	if len(h) > 253 || len(labels) < 2 {
		return "", invalid("%q is not a valid hostname; use a full name like app.example.com", h)
	}
	for _, l := range labels {
		if !IsLabel(l) {
			return "", invalid("%q is not a valid hostname (label %q)", h, l)
		}
	}
	switch tld := labels[len(labels)-1]; {
	case tld == "localhost":
		return "", invalid("%q is a localhost name; domains must be public hostnames", h)
	case numericRe.MatchString(tld):
		return "", invalid("%q is not a valid hostname (all-numeric top-level label %q)", h, tld)
	}
	return h, nil
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}
