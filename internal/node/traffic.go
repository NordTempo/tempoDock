package node

import (
	"context"
	"time"
)

// Traffic counts the requests Caddy proxies to routes with Traffic set,
// from its access log (ADR 0033). Counts are kept in memory per hostname
// until the control plane drains them, once a minute.
type Traffic interface {
	// DrainTraffic returns what was counted per hostname since the last
	// call, and starts over. Hostnames without requests are left out.
	DrainTraffic(ctx context.Context) ([]HostTraffic, error)
}

// HostTraffic is what one hostname served between two drains.
type HostTraffic struct {
	Host string
	// Key is the Key of the route with a Path that served the requests,
	// "" for the hostname's own route.
	Key      string
	Requests uint64
	// Status counts responses by class: 1xx and 2xx, 3xx, 4xx, 5xx.
	Status [4]uint64
	// Bytes is the response bytes sent.
	Bytes uint64
	// Duration is the time the requests took, summed.
	Duration time.Duration
	// Paths are the most requested method and path pairs, most first,
	// with IDs in paths replaced by ":id".
	Paths []PathCount
	// Bots are the requests of each bot Dock recognises by its user
	// agent (internal/analytics/bots, ADR 0116), most first.
	Bots []BotCount
	// Documents are the pages browsers loaded (ADR 0119): GETs answered
	// 2xx that the browser fetched as a document, bots' left out. The
	// analytics script's page loads are set against them.
	Documents uint64
}

// BotCount is one bot's requests to a hostname and the bytes sent back;
// ID is internal/analytics/bots' ID.
type BotCount struct {
	ID       string
	Requests uint64
	Bytes    uint64
	// Refused and Slowed are the requests crawler rules answered 403 and
	// 429 (ADR 0123), among Requests; Bytes are the other requests'.
	Refused, Slowed uint64
}

// PathCount is how often one method and path was requested, how many of
// those answered 5xx, and how long they took (ADR 0075): Latency counts
// the requests under each of LatencyBounds, the last one those past them.
type PathCount struct {
	Method   string
	Path     string
	Requests uint64
	Errors   uint64
	Latency  [len(LatencyBounds) + 1]uint64
}

// LatencyBounds are the upper bounds of PathCount.Latency's buckets.
var LatencyBounds = [...]time.Duration{
	5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond,
	250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2500 * time.Millisecond,
}

// LatencyBucket is the PathCount.Latency bucket d falls in.
func LatencyBucket(d time.Duration) int {
	for i, b := range LatencyBounds {
		if d < b {
			return i
		}
	}
	return len(LatencyBounds)
}
