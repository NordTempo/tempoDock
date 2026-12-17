package status

import (
	"slices"
	"testing"

	"github.com/NordTempo/tempoDock/internal/core/uptime"
)

// Downs are counted per day: split at midnight, overlapping ones once,
// an open one until now.
func TestDayDowntime(t *testing.T) {
	since := int64(40 * uptime.Day)
	now := since + 3*uptime.Day + 3600
	at := func(d int, sec int64) int64 { return since + int64(d)*uptime.Day + sec }
	for _, tc := range []struct {
		spans []downSpan
		want  []int64
	}{
		{[]downSpan{{at(1, 600), at(1, 900)}}, []int64{0, 300, 0, 0}},
		{[]downSpan{{at(0, uptime.Day-60), at(1, 60)}}, []int64{60, 60, 0, 0}},
		// Two checks down together count once.
		{[]downSpan{{at(2, 0), at(2, 600)}, {at(2, 300), at(2, 900)}, {at(2, 1000), at(2, 1060)}}, []int64{0, 0, 960, 0}},
		// Still down: until now.
		{[]downSpan{{at(3, 600), now}}, []int64{0, 0, 0, 3000}},
	} {
		got := dayDowntime(tc.spans, since, now)[:4]
		if !slices.Equal(got, tc.want) {
			t.Errorf("%v: %v, want %v", tc.spans, got, tc.want)
		}
	}
}
