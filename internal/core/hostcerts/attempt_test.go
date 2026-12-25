package hostcerts

import (
	"testing"
	"time"
)

// TestAttempt: renewal at a third of the lifetime before the end,
// what is due when, and the backoff.
func TestAttempt(t *testing.T) {
	at := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	from, until := at.Add(-10*24*time.Hour), at.Add(80*24*time.Hour)
	if got := RenewAt(from, until); !got.Equal(until.Add(-30 * 24 * time.Hour)) {
		t.Errorf("RenewAt of a 90-day certificate = %v", got)
	}
	if got := RenewAt(at, at.Add(6*24*time.Hour)); !got.Equal(at.Add(4 * 24 * time.Hour)) {
		t.Errorf("RenewAt of a 6-day certificate = %v", got)
	}

	soon, past := at.Add(time.Minute), at.Add(-time.Minute)
	issued := Attempt{NotBefore: &from, NotAfter: &until}
	for _, c := range []struct {
		name   string
		a      Attempt
		kicked bool
		due    bool
		next   time.Time
	}{
		{"never tried", Attempt{}, false, true, time.Time{}},
		{"issued", issued, false, false, RenewAt(from, until)},
		{"renewal due", Attempt{NotBefore: new(at.Add(-70 * 24 * time.Hour)), NotAfter: new(at.Add(20 * 24 * time.Hour))}, false, true, at.Add(-10 * 24 * time.Hour)},
		{"retry later", Attempt{Error: "x", RetryAt: &soon, NotBefore: &from, NotAfter: &until}, true, false, soon},
		{"retry due", Attempt{Error: "x", RetryAt: &past}, false, true, past},
		{"waiting, timer", Attempt{Error: "x", NotBefore: &from, NotAfter: &until}, false, false, until},
		{"waiting, kicked", Attempt{Error: "x"}, true, true, time.Time{}},
	} {
		if got := c.a.Due(c.kicked, at); got != c.due {
			t.Errorf("%s: due = %v", c.name, got)
		}
		if got := c.a.Next(at); !got.Equal(c.next) {
			t.Errorf("%s: next = %v, want %v", c.name, got, c.next)
		}
	}

	for attempts, want := range map[int64]time.Duration{1: 5 * time.Minute, 2: 10 * time.Minute, 4: 40 * time.Minute, 7: 5*time.Hour + 20*time.Minute, 8: 6 * time.Hour, 30: 6 * time.Hour} {
		if got := Backoff(attempts); got != want {
			t.Errorf("backoff after %d = %v, want %v", attempts, got, want)
		}
	}
}
