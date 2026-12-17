package sites

import (
	"fmt"
	"testing"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// TestReleaseVerdict weighs changes: past chance and big enough, one
// way or both, and too few sessions to tell.
func TestReleaseVerdict(t *testing.T) {
	side := func(sessions, bounced, visitors, converted int64, lcp float64) analytics.WindowStats {
		return analytics.WindowStats{Sessions: sessions, Bounced: bounced, Visitors: visitors, Converted: converted, LCP: lcp, LCPSamples: sessions}
	}
	for _, tc := range []struct {
		name          string
		before, after analytics.WindowStats
		want          string
		changes       []apitypes.ReleaseChange
	}{
		{"too few sessions", side(20, 0, 20, 10, 1000), side(20, 20, 20, 0, 3000), "early", nil},
		{"noise", side(1000, 500, 900, 150, 1600), side(1000, 520, 900, 140, 1700), "same", nil},
		{"slower paint", side(1000, 500, 900, 150, 1600), side(1000, 500, 900, 150, 2300), "worse",
			[]apitypes.ReleaseChange{{Metric: "lcp", Worse: true}}},
		{"fewer goals, faster", side(2000, 1000, 1800, 300, 2300), side(2000, 1000, 1800, 200, 1600), "mixed",
			[]apitypes.ReleaseChange{{Metric: "goal_rate", Worse: true}, {Metric: "lcp"}}},
		{"fewer bounces", side(2000, 1200, 1800, 0, 1600), side(2000, 1000, 1800, 0, 1600), "better",
			[]apitypes.ReleaseChange{{Metric: "bounce_rate"}}},
	} {
		got, changes := releaseVerdict(tc.before, tc.after, true)
		if got != tc.want || fmt.Sprint(changes) != fmt.Sprint(append([]apitypes.ReleaseChange{}, tc.changes...)) {
			t.Errorf("%s: %s %v, want %s %v", tc.name, got, changes, tc.want, tc.changes)
		}
	}
}
