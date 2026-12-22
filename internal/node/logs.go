package node

import "time"

// LogOptions select which log lines to stream.
type LogOptions struct {
	Follow bool
	// Tail limits the backlog to the last N lines. Zero means all.
	Tail  int
	Since time.Time
}

// LogLine is one line of container output.
type LogLine struct {
	Time   time.Time
	Stream string // "stdout" or "stderr"
	Text   string
	// Err is set on the last value of a stream that failed partway, which
	// has no text; a stream that ends without one is complete.
	Err error
}

// LogLimits bound a service's log archives on a server (ADR 0046,
// [logs] in the control plane's config). Zero means no limit.
type LogLimits struct {
	// MaxBytes caps the service's archives, compressed; the oldest files
	// go first.
	MaxBytes int64
	// MaxAge removes archives last written longer ago than this.
	MaxAge time.Duration
	// MaxTotalBytes caps every service's archives on the server together,
	// compressed; the oldest files go first, whatever their service.
	MaxTotalBytes int64
}

// LogArchive is what Containers.ArchiveLogs wrote: the container's
// service and release IDs (from its labels) and the compressed bytes
// added to the release's archive.
type LogArchive struct {
	Service, Release string
	Bytes            int64
}

// LogArchiveQuery selects a release's archived lines. Service and
// Release are IDs (decimal). Tail keeps the last N lines (0 for all);
// Since drops lines before it.
type LogArchiveQuery struct {
	Service, Release string
	Tail             int
	Since            time.Time
}

// LogPrune is one retention pass over a server's log archives: Limits
// for every service in KeepServices (IDs), and every other service's
// archives removed.
type LogPrune struct {
	KeepServices []string
	Limits       LogLimits
}
