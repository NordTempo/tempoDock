package node

import (
	"math"
)

// LatencyQuantile is the duration, in ms, that a share q of requests
// stayed under, interpolated within its bucket; counts are by
// LatencyBucket. 0 without requests.
func LatencyQuantile(counts [len(LatencyBounds) + 1]int64, q float64) float64 {
	var total int64
	for _, n := range counts {
		total += n
	}
	if total == 0 {
		return 0
	}
	rank := q * float64(total)
	var seen float64
	for i, n := range counts {
		if n == 0 || seen+float64(n) < rank {
			seen += float64(n)
			continue
		}
		lo, hi := 0.0, 0.0
		if i > 0 {
			lo = float64(LatencyBounds[i-1].Milliseconds())
		}
		if i < len(LatencyBounds) {
			hi = float64(LatencyBounds[i].Milliseconds())
		} else {
			hi = 2 * lo
		}
		return math.Round((lo+(hi-lo)*(rank-seen)/float64(n))*10) / 10
	}
	return float64(LatencyBounds[len(LatencyBounds)-1].Milliseconds()) * 2
}
