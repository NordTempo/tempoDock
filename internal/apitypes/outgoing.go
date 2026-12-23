package apitypes

import "time"

// OutgoingTracing is whether Dock can see what a service calls: it counts
// the requests its traces report.
type OutgoingTracing string

const (
	// OutgoingTraced: the service sent traces in the range.
	OutgoingTraced OutgoingTracing = "traced"
	// OutgoingSilent: Dock gives the service the variables, but it sent
	// no traces: it has no OpenTelemetry SDK, or hasn't been deployed
	// since tracing was turned on.
	OutgoingSilent OutgoingTracing = "silent"
	// OutgoingTracingOff: tracing is off in this Dock.
	OutgoingTracingOff OutgoingTracing = "off"
	// OutgoingElsewhere: a variable the service sets sends its traces
	// somewhere else (ServiceOutgoing.ExportsElsewhere).
	OutgoingElsewhere OutgoingTracing = "elsewhere"
	// OutgoingOldServer: the service's server runs a dock from before
	// outgoing requests were counted; updating it starts the counts.
	OutgoingOldServer OutgoingTracing = "old_server"
	// OutgoingUnreachable: apps on the service's server can't reach
	// Dock's trace ingest.
	OutgoingUnreachable OutgoingTracing = "unreachable"
)

// ServiceOutgoing is the HTTP requests a service made to other sites over
// a range, counted from every client span it sent, before Dock samples
// them (ADR 2026-12-23-outgoing-requests). Calls to its environment's own
// services aren't in it. Points cover the range, the rest a since and
// until in it. With a host, all of it is that host's.
type ServiceOutgoing struct {
	Project           string          `json:"project"`
	Environment       string          `json:"environment"`
	Service           string          `json:"service"`
	Range             TrafficRange    `json:"range" enum:"24h,7d,30d"`
	ResolutionSeconds int             `json:"resolution_seconds"`
	Since             time.Time       `json:"since" doc:"Start of everything but Points"`
	Tracing           OutgoingTracing `json:"tracing" enum:"traced,silent,off,elsewhere,old_server,unreachable" doc:"traced: it sent traces in the range; silent: it could, but sent none; off: tracing is off in this Dock; elsewhere: exports_elsewhere sends its traces somewhere else; old_server: its server's dock must be updated to count; unreachable: apps on its server can't reach Dock's trace ingest"`
	ExportsElsewhere  string          `json:"exports_elsewhere,omitempty" doc:"The variable that sends its traces somewhere else"`
	CountedSince      *time.Time      `json:"counted_since,omitempty" doc:"The hour Dock began to count this service's requests; a week without traces starts it over"`
	Host              string          `json:"host,omitempty"`
	Totals            OutgoingCounts  `json:"totals"`
	Points            []OutgoingPoint `json:"points" doc:"Intervals without requests are left out; the last is the interval so far"`
	// LatencyBoundsMS are the upper bounds of OutgoingPoint.Latency's
	// buckets; the last bucket has no bound.
	LatencyBoundsMS []int64          `json:"latency_bounds_ms"`
	LineSeconds     int              `json:"line_seconds" doc:"What each number of a host's lines covers"`
	Hosts           []OutgoingHost   `json:"hosts" doc:"The 200 most requested, most first"`
	OtherHosts      *OutgoingCounts  `json:"other_hosts,omitempty" doc:"The hosts not listed, together"`
	Answers         []OutgoingAnswer `json:"answers,omitempty" doc:"With a host: what it answered, over the hours the range touches"`
	Paths           []OutgoingPath   `json:"paths,omitempty" doc:"With a host: its most requested methods and paths, over the hours the range touches; IDs in paths are :id"`
}

// OutgoingCounts are the outgoing requests of an interval. Refused are
// those answered 403 or 429, Failed those answered 5xx or not at all.
type OutgoingCounts struct {
	Requests      int64   `json:"requests"`
	Refused       int64   `json:"refused" doc:"Answered 403 or 429"`
	Failed        int64   `json:"failed" doc:"Answered 5xx, or not at all"`
	AvgDurationMS float64 `json:"avg_duration_ms"`
	P95MS         float64 `json:"p95_ms"`
}

// OutgoingPoint is a service's outgoing requests in one interval.
type OutgoingPoint struct {
	Time time.Time `json:"time" doc:"Start of the interval"`
	OutgoingCounts
	Latency []int64 `json:"latency" doc:"Requests by how long they took: one count per bucket of latency_bounds_ms, then those past the last"`
}

// OutgoingHost is what a service asked one host.
type OutgoingHost struct {
	Host string `json:"host" doc:"With its port, unless it is the scheme's"`
	OutgoingCounts
	PeakPerMinute float64   `json:"peak_per_minute" doc:"Requests a minute in the busiest interval"`
	FirstSeen     time.Time `json:"first_seen" doc:"The first hour of the last 30 days it was called in"`
	Line          []int64   `json:"line" doc:"Requests over the range, line_seconds each"`
	RefusedLine   []int64   `json:"refused_line"`
}

// OutgoingAnswer is how many requests got one HTTP status.
type OutgoingAnswer struct {
	Status   int   `json:"status" doc:"0: no answer"`
	Requests int64 `json:"requests"`
}

// OutgoingPath is how often one method and path of a host was requested.
type OutgoingPath struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Requests int64  `json:"requests"`
	Refused  int64  `json:"refused"`
}
