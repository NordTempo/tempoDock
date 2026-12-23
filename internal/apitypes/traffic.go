package apitypes

import "time"

// TrafficRange is how far back traffic statistics go: 24h has a point per
// minute, 7d and 30d one per hour (ADR 0033).
type TrafficRange string

// Traffic ranges.
const (
	TrafficRange24h TrafficRange = "24h"
	TrafficRange7d  TrafficRange = "7d"
	TrafficRange30d TrafficRange = "30d"
)

// ServiceTraffic is what a service's domains served over a range: the
// requests Caddy proxied to it, counted from its access log (ADR 0033).
// Totals and Paths cover whole hours: those of the range from the start
// of the hour it starts in (Since), or those a since and until touch.
type ServiceTraffic struct {
	Project           string         `json:"project"`
	Environment       string         `json:"environment"`
	Service           string         `json:"service"`
	Range             TrafficRange   `json:"range" enum:"24h,7d,30d"`
	ResolutionSeconds int            `json:"resolution_seconds"`
	Since             time.Time      `json:"since" doc:"Start of Totals and Paths"`
	Totals            TrafficCounts  `json:"totals"`
	Points            []TrafficPoint `json:"points"`
	// LatencyBoundsMS are the upper bounds of TrafficPoint.Latency's
	// buckets; the last bucket has no bound.
	LatencyBoundsMS []int64       `json:"latency_bounds_ms"`
	Paths           []TrafficPath `json:"paths" doc:"The most requested methods and paths, most first; IDs in paths are :id"`
}

// ProjectsTraffic is every project's requests per hour over the last
// 24 hours, for the Projects page's order by traffic.
type ProjectsTraffic struct {
	Since    time.Time        `json:"since" doc:"Start of the first hour"`
	Projects []ProjectTraffic `json:"projects" doc:"Projects with requests in the last 24 hours, by name"`
}

// ProjectTraffic is one project's requests per hour, across its
// environments and services.
type ProjectTraffic struct {
	Project  string  `json:"project"`
	Requests []int64 `json:"requests" doc:"Requests in each of the 24 hours, oldest first; the last is the hour so far"`
}

// TrafficCounts are the requests of an interval.
type TrafficCounts struct {
	Requests int64 `json:"requests"`
	// Status2xx counts 1xx responses too.
	Status2xx     int64   `json:"status_2xx"`
	Status3xx     int64   `json:"status_3xx"`
	Status4xx     int64   `json:"status_4xx"`
	Status5xx     int64   `json:"status_5xx"`
	Bytes         int64   `json:"bytes" doc:"Response bytes sent"`
	AvgDurationMS float64 `json:"avg_duration_ms"`
}

// TrafficPoint is a service's traffic in one interval.
type TrafficPoint struct {
	Time time.Time `json:"time" doc:"Start of the interval"`
	TrafficCounts
	Latency []int64 `json:"latency,omitempty" doc:"Requests by how long they took: one count per bucket of latency_bounds_ms, then those past the last. Counted on the most requested paths, so they can add up to less than requests; absent when not measured"`
}

// TrafficPath is how often one method and path was requested.
type TrafficPath struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Requests int64  `json:"requests"`
	// Errors are the requests answered 5xx. P50MS, P95MS and P99MS are
	// how long requests took, from a histogram of every request (ADR
	// 0075), never sampled; 0 for paths counted before Dock kept it.
	Errors int64   `json:"errors"`
	P50MS  float64 `json:"p50_ms,omitempty"`
	P95MS  float64 `json:"p95_ms,omitempty"`
	P99MS  float64 `json:"p99_ms,omitempty"`
}
