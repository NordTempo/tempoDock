// Package twofactor is the arithmetic of second factors (ADR 0057):
// authenticator app codes (RFC 6238, SHA-1, six digits, 30 seconds),
// recovery codes, and how long wrong codes make a person wait. Core keeps
// the factors, the sessions they finish and the counting of failures.
package twofactor

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238's default, the one every authenticator app supports
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// Period is how many seconds one code lasts.
	Period = 30
	digits = 6

	drift = 1
)

// Encoding writes a key the way authenticator apps read it.
var Encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewKey returns a new random authenticator app key.
func NewKey() []byte {
	k := make([]byte, 20)
	_, _ = rand.Read(k)
	return k
}

// Step is the time step t falls in.
func Step(t time.Time) int64 { return t.Unix() / Period }

// Code is key's code at step.
func Code(key []byte, step int64) string {
	mac := hmac.New(sha1.New, key)
	_ = binary.Write(mac, binary.BigEndian, step)
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", digits, n%1_000_000)
}

// Match reports whether code is key's at t, a step either side
// allowed, and the step it matched, for refusing it a second time.
func Match(key []byte, code string, t time.Time) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != digits {
		return 0, false
	}
	now := Step(t)
	for d := int64(-drift); d <= drift; d++ {
		if subtle.ConstantTimeCompare([]byte(Code(key, now+d)), []byte(code)) == 1 {
			return now + d, true
		}
	}
	return 0, false
}

// URI is the otpauth:// URI an authenticator app scans to add key.
func URI(key []byte, issuer, email string) string {
	q := url.Values{
		"secret": {Encoding.EncodeToString(key)}, "issuer": {issuer},
		"algorithm": {"SHA1"}, "digits": {fmt.Sprint(digits)}, "period": {fmt.Sprint(Period)},
	}
	return "otpauth://totp/" + url.PathEscape(issuer+":"+email) + "?" + q.Encode()
}
