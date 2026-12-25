package hostcerts

import "time"

const (
	// RetryMin and RetryMax bound Backoff.
	RetryMin = 5 * time.Minute
	RetryMax = 6 * time.Hour
	// AlertAfter is how many failed attempts in a row raise an alert.
	AlertAfter = 3
)

// Attempt is where getting or renewing a certificate over DNS-01 is: a
// domain's here, or a base domain's wildcard.
type Attempt struct {
	// NotBefore and NotAfter are the held certificate's validity, nil
	// without one.
	NotBefore, NotAfter *time.Time
	// Error is why the last attempt failed. RetryAt is when to try again;
	// nil after a failure waits for a change.
	Error   string
	RetryAt *time.Time
}

// RenewAt is when a certificate is due for renewal: a third of its
// lifetime before it ends.
func RenewAt(notBefore, notAfter time.Time) time.Time {
	return notAfter.Add(-notAfter.Sub(notBefore) / 3)
}

// Due reports whether to try at the time at; kicked says something
// changed, which a failure without a RetryAt waits for.
func (a Attempt) Due(kicked bool, at time.Time) bool {
	switch {
	case a.RetryAt != nil:
		return !at.Before(*a.RetryAt)
	case a.Error != "":
		return kicked
	case a.NotAfter == nil:
		return true
	default:
		return !at.Before(RenewAt(*a.NotBefore, *a.NotAfter))
	}
}

// Next is when to look at it again: the retry, the renewal or the expiry;
// zero when only a change helps.
func (a Attempt) Next(at time.Time) time.Time {
	var next time.Time
	if a.RetryAt != nil {
		next = *a.RetryAt
	}
	if a.Valid(at) {
		t := *a.NotAfter
		if a.Error == "" {
			t = RenewAt(*a.NotBefore, *a.NotAfter)
		}
		next = sooner(next, t)
	}
	return next
}

// Valid reports whether a certificate is held that hasn't expired.
func (a Attempt) Valid(at time.Time) bool { return a.NotAfter != nil && at.Before(*a.NotAfter) }

// Backoff is how long to wait after the given number of failures in a row.
func Backoff(attempts int64) time.Duration {
	return min(RetryMin<<min(max(attempts-1, 0), 10), RetryMax)
}

func sooner(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}
