package node

import (
	"context"
	"time"
)

// Outgoing counts the HTTP requests apps make to other sites, from the
// client spans their OpenTelemetry SDKs send the trace ingest, before any
// is sampled away. Counts are kept in memory until the control plane
// drains them, once a minute.
type Outgoing interface {
	// DrainOutgoing returns what was counted per release since the last
	// call, and starts over. A release that sent spans but called no other
	// site is listed without hosts; one that sent none isn't.
	DrainOutgoing(ctx context.Context) ([]ReleaseOutgoing, error)
}

// Limits of what is counted between two drains, so a drain fits in one
// message of the node link and no release takes all of it: the hosts a
// release has by name (requests to more are added to the host "") and its
// paths, a host's statuses, a path's length, and a server's releases with
// the hosts and paths of them all.
const (
	MaxOutgoingHosts       = 200
	MaxOutgoingPaths       = 500
	MaxOutgoingAnswers     = 8
	MaxOutgoingPathLen     = 160
	MaxOutgoingReleases    = 2000
	MaxServerOutgoingHosts = 600
	MaxServerOutgoingPaths = 2000
)

// ReleaseOutgoing is what one release of a service called between two
// drains, most requested host first.
type ReleaseOutgoing struct {
	Service, Release int64
	Hosts            []OutgoingHost
}

// OutgoingHost is the requests a release made to one host: a name or an
// address, with its port unless it is the scheme's. The host "" is every
// host past MaxOutgoingHosts.
type OutgoingHost struct {
	Host     string
	Requests uint64
	// Refused are the requests answered 403 or 429; Failed those answered
	// 5xx or not at all.
	Refused, Failed uint64
	// Duration is the time the requests took, summed; Latency counts them
	// by LatencyBounds.
	Duration time.Duration
	Latency  [len(LatencyBounds) + 1]uint64
	Answers  []OutgoingAnswer
	Paths    []OutgoingPath
}

// OutgoingAnswer is how many requests got one HTTP status; 0 is no answer.
type OutgoingAnswer struct {
	Status   int
	Requests uint64
}

// OutgoingPath is how often one method and path of a host was requested,
// and how many of those it refused. IDs in the path are ":id".
type OutgoingPath struct {
	Method, Path      string
	Requests, Refused uint64
}
