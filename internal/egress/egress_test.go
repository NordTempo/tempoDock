package egress

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestGuard(t *testing.T) {
	platform := &Guard{What: "alerts"}
	org := &Guard{What: "alerts", Private: true, Allow: []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")}}
	for _, c := range []struct {
		g    *Guard
		host string
		want string
	}{
		{platform, "203.0.113.7", ""},
		{platform, "192.168.1.1", ""},
		{platform, "localhost", "this server itself"},
		{platform, "::ffff:127.0.0.1", "127.0.0.1 is this server itself"},
		{platform, "169.254.169.254", "cloud metadata"},
		{org, "203.0.113.7", ""},
		{org, "192.168.1.1", "private address"},
		{org, "fd00::1", "private address"},
		{org, "10.9.4.2", ""},
		{org, "dock.example.com", ""},
	} {
		err := c.g.HostErr(c.host)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("HostErr(%q) with Private %v = %v, want %q", c.host, c.g.Private, err, c.want)
		}
	}
	if err := org.Control("tcp", "100.64.1.1:443", nil); err == nil {
		t.Error("Control let an org's traffic reach the tailnet")
	}
	org.AllowLoopback(true)
	if err := org.Control("tcp", "127.0.0.1:8080", nil); err != nil || !org.Loopback() {
		t.Errorf("Control refused loopback it was allowed: %v", err)
	}
}

// Slack's rate limit (429 with Retry-After) makes the next attempt wait as
// long as it asks; an answer retrying can't change (404 no_service for a
// removed webhook, 410 channel_is_archived) ends the retries at once.
func TestRetryAfterAndFinalAnswers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, "rate_limited")
	}))
	t.Cleanup(srv.Close)
	err := Post(t.Context(), srv.Client(), srv.URL, []byte(`{"text":"x"}`), nil, nil)
	if e, ok := errors.AsType[*Error](err); !ok || e.RetryAfter != 30*time.Second || e.Final() || !strings.Contains(e.Error(), "429") {
		t.Fatalf("post to a rate limited webhook = %v", err)
	}

	backoff := []time.Duration{0, 10 * time.Second, time.Minute, 5 * time.Minute}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var at []time.Duration
		answers := []error{&Error{Status: http.StatusTooManyRequests, RetryAfter: 2 * time.Minute}, &Error{Status: http.StatusServiceUnavailable}, nil}
		err := Retry(t.Context(), backoff, func() error {
			at = append(at, time.Since(start))
			e := answers[0]
			answers = answers[1:]
			return e
		})
		// The 10 s backoff stretched to the 2 minutes asked, then 1 minute.
		if want := []time.Duration{0, 2 * time.Minute, 3 * time.Minute}; err != nil || !slices.Equal(at, want) {
			t.Fatalf("attempts at %v (%v), want %v", at, err, want)
		}
		for _, status := range []int{400, 403, 404, 410} {
			calls := 0
			err := Retry(t.Context(), backoff, func() error { calls++; return &Error{Status: status} })
			if calls != 1 || err == nil {
				t.Errorf("a %d answer was tried %d times (%v)", status, calls, err)
			}
		}
	})
}
