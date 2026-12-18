package twofactor

import (
	"testing"
	"time"
)

func TestCodes(t *testing.T) {
	// RFC 6238 appendix B, SHA-1, cut to six digits.
	key := []byte("12345678901234567890")
	for _, tc := range []struct {
		unix int64
		code string
	}{{59, "287082"}, {1111111109, "081804"}, {1234567890, "005924"}, {2000000000, "279037"}} {
		if got := Code(key, tc.unix/Period); got != tc.code {
			t.Errorf("code at %d = %s, want %s", tc.unix, got, tc.code)
		}
	}

	at := time.Unix(1234567890, 0)
	step := Step(at)
	for d, ok := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		got, matched := Match(key, Code(key, step+d), at)
		if matched != ok || (ok && got != step+d) {
			t.Errorf("drift %d steps: matched %v at step %d, want %v", d, matched, got, ok)
		}
	}
	if _, ok := Match(key, "12345", at); ok {
		t.Error("a 5-digit code matched")
	}
}

func TestWait(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		failures int64
		since    time.Duration
		wait     time.Duration
		locked   bool
	}{
		{9, 0, 0, false},
		{10, 0, time.Second, false},
		{12, time.Second, 3 * time.Second, false},
		{40, 0, MaxWait, false},
		{40, MaxWait, 0, false},
		{100, 0, 0, true},
	} {
		last := at.Add(-tc.since)
		wait, locked := Wait(tc.failures, &last, at)
		if wait != tc.wait || locked != tc.locked {
			t.Errorf("%d failures, last %s ago: wait %s locked %v, want %s %v", tc.failures, tc.since, wait, locked, tc.wait, tc.locked)
		}
	}
}
