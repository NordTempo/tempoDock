package twofactor

import (
	"crypto/rand"
	"strings"
	"time"
)

const recoveryAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"

// RecoveryCodeCount is how many recovery codes a person gets at a time.
const RecoveryCodeCount = 10

const recoveryCodeLen = 16

// RecoveryCodes returns a new set of recovery codes, grouped by four
// like abcd-efgh-ijkm-npqr; store a hash of NormalizeRecoveryCode(code).
func RecoveryCodes() []string {
	var codes []string
	for range RecoveryCodeCount {
		b := make([]byte, recoveryCodeLen)
		_, _ = rand.Read(b)
		var s strings.Builder
		for i, x := range b {
			if i > 0 && i%4 == 0 {
				s.WriteByte('-')
			}
			s.WriteByte(recoveryAlphabet[x%32])
		}
		codes = append(codes, s.String())
	}
	return codes
}

// NormalizeRecoveryCode is a recovery code as stored and compared:
// lower case, without dashes or spaces.
func NormalizeRecoveryCode(s string) string {
	return strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(s)))
}

const (
	// BackoffAfter is how many wrong codes in a row a person gets before
	// each one makes them wait, doubling up to MaxWait.
	BackoffAfter = 10
	// LockAt is how many wrong codes in a row lock codes until an
	// operator resets them or the password is reset.
	LockAt = 100
	// MaxWait is the longest a wrong code makes a person wait.
	MaxWait = time.Hour
)

// Wait is how long a person with failures wrong codes in a row, the last
// at last, waits at t before the next try, and whether codes are locked.
func Wait(failures int64, last *time.Time, t time.Time) (time.Duration, bool) {
	if failures >= LockAt {
		return 0, true
	}
	if failures < BackoffAfter || last == nil {
		return 0, false
	}
	d := min(time.Second<<min(failures-BackoffAfter, 12), MaxWait)
	return max(0, last.Add(d).Sub(t)), false
}
