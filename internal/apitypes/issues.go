package apitypes

import "time"

// Error issues (ADR 0062, "One place for errors"): errors grouped by
// fingerprint from three sources, per service, for an org's members.

// ErrorSource is where an issue's errors come from.
type ErrorSource string

// Error sources.
const (
	// ErrorFromFrontend: browser errors Dock Analytics collected on the
	// service's site (ADR 0037).
	ErrorFromFrontend ErrorSource = "frontend"
	// ErrorFromLogs: errors the service's containers logged (a stated
	// error level, a stack trace, a panic), read from their output as it
	// is written.
	ErrorFromLogs ErrorSource = "logs"
	// ErrorFromTraffic: a spike of 5xx answers from the service.
	ErrorFromTraffic ErrorSource = "traffic"
)

// ErrorState is where an issue stands.
type ErrorState string

// Error states, the order an issue list puts them in.
const (
	// ErrorNew: first seen in the last 24 hours.
	ErrorNew ErrorState = "new"
	// ErrorRegressed: seen again after it was resolved (by a person, or
	// by itself after 7 days without one).
	ErrorRegressed ErrorState = "regressed"
	// ErrorOngoing: first seen more than 24 hours ago and still seen.
	ErrorOngoing ErrorState = "ongoing"
	// ErrorResolved: resolved and not seen since.
	ErrorResolved ErrorState = "resolved"
	// ErrorIgnored: ignored by a person; seen again, it stays ignored
	// until the time, count or spike it was ignored until.
	ErrorIgnored ErrorState = "ignored"
)

// ErrorIssue is one group of errors with the same fingerprint in one
// service.
type ErrorIssue struct {
	ID          int64       `json:"id"`
	Fingerprint string      `json:"fingerprint" doc:"Stable within the service: the error's type, its message without numbers and IDs, and its top stack frames, hashed"`
	Source      ErrorSource `json:"source" enum:"frontend,logs,traffic"`
	State       ErrorState  `json:"state" enum:"new,regressed,ongoing,resolved,ignored"`
	// Title is the error's type and message ("TypeError: Cannot read
	// properties of undefined"); Culprit where it happened: the top frame
	// of its stack ("Cart.total (src/cart.ts:42)") or a route ("POST
	// /api/checkout").
	Title       string `json:"title"`
	Culprit     string `json:"culprit,omitempty"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	// Count is every error of the issue Dock has counted; Trend the last
	// 24 hours' counts, an hour each, oldest first.
	Count     int64     `json:"count"`
	Trend     []int64   `json:"trend"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	// FirstRelease and LastRelease are the service's releases it was
	// first and last seen in; 0 when not known.
	FirstRelease int64      `json:"first_release,omitempty"`
	LastRelease  int64      `json:"last_release,omitempty"`
	ResolvedAt   *time.Time `json:"resolved_at,omitempty"`
	ResolvedBy   string     `json:"resolved_by,omitempty"`
	IgnoredAt    *time.Time `json:"ignored_at,omitempty"`
	IgnoredBy    string     `json:"ignored_by,omitempty"`
	// IgnoredUntil, IgnoredUntilCount and IgnoredUntilSpike say how long
	// an ignored issue stays ignored; none of them, for good.
	IgnoredUntil      *time.Time `json:"ignored_until,omitempty" doc:"Ignored until then: after it, seen again, it comes back"`
	IgnoredUntilCount int64      `json:"ignored_until_count,omitempty" doc:"Ignored until its count reaches this"`
	IgnoredUntilSpike bool       `json:"ignored_until_spike,omitempty" doc:"Ignored until it spikes: then it comes back with an alert"`
	// RegressedAt is when it was seen again after it was resolved, while
	// it is regressed.
	RegressedAt *time.Time `json:"regressed_at,omitempty"`
	// Changed is set in a list with a since time for an open issue that
	// is new, came back or began to spike since then.
	Changed bool `json:"changed,omitempty"`
	// Spike is set while an ongoing issue spikes: the last full hour or
	// the one running has at least 20 errors and 10 times its usual rate.
	Spike *ErrorSpike `json:"spike,omitempty"`
}

// IgnoreErrorRequest says how long to ignore an issue: until a time,
// for More errors, or until it spikes; none of them ignores it for good.
type IgnoreErrorRequest struct {
	Until *time.Time `json:"until,omitempty" doc:"Ignore until this time; seen after it, the issue comes back"`
	More  int64      `json:"more,omitempty" minimum:"0" maximum:"1000000000" doc:"Ignore for this many more errors"`
	Spike bool       `json:"spike,omitempty" doc:"Ignore until it spikes: an hour with 20 errors and 10 times its usual rate"`
}

// ErrorSpike is an issue's spike: since when, against what rate.
type ErrorSpike struct {
	// Since is the first hour of the run of hours over the threshold.
	Since time.Time `json:"since"`
	// Usual is the issue's errors per hour in the week before its last
	// two hours, counting only the hours since it was first seen.
	Usual float64 `json:"usual"`
}

// ErrorIssueDetail is an issue with its latest sample: a stack trace, a
// log excerpt or the 5xx counts, at most 8 KB.
type ErrorIssueDetail struct {
	ErrorIssue
	Sample string `json:"sample"`
	// LatestTrace is the newest trace with this error (ADR 0075): a span
	// whose exception has the issue's fingerprint, around the last time
	// it was seen. Set for log errors while tracing is on.
	LatestTrace *TraceRef `json:"latest_trace,omitempty" doc:"The newest trace with this error, while tracing is on"`
	// Week is the last 7 days' counts, an hour each, oldest first, from
	// the hour WeekFrom; Trend is its last 24. Releases are the service's
	// releases that went live in that week, newest first.
	Week     []int64        `json:"week"`
	WeekFrom time.Time      `json:"week_from" doc:"The hour Week's first count is for"`
	Releases []ErrorRelease `json:"releases"`
	// Site is the service's site for a browser error, and Group the
	// error's group there: the site's analytics tell where it happened
	// (GET /projects/{project}/sites/{site}/errors/{group}).
	Site  string `json:"site,omitempty"`
	Group string `json:"group,omitempty"`
}

// ErrorFacet counts the open issues (not resolved) of one service, for
// the errors page's tree of projects and services.
type ErrorFacet struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	Issues      int    `json:"issues"`
	// New counts issues that are new or regressed; Events the errors of
	// all its issues in the last 24 hours.
	New    int   `json:"new"`
	Events int64 `json:"events"`
}

// ErrorList is the errors page: the issues that match its filters, new
// and regressed first, then by last seen; and the facets of every
// service in the org's matching environment, so the tree shows where
// errors are whatever service is picked (null when asked without them).
type ErrorList struct {
	Issues []ErrorIssue `json:"issues"`
	Facets []ErrorFacet `json:"facets"`
	// Truncated says there were more issues than the list holds.
	Truncated bool `json:"truncated,omitempty"`
	// Since is the list's since time, which Changed counts from; SeenAt
	// is your seen time when since was seen.
	Since  *time.Time `json:"since,omitempty"`
	SeenAt *time.Time `json:"seen_at,omitempty"`
	// Releases are the releases you can see that went live since the
	// list's since time, newest first, at most 100; absent without one.
	Releases []ErrorRelease `json:"releases,omitempty"`
}

// ErrorRelease is a release that went live, which the Errors page shows
// its changes next to.
type ErrorRelease struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	Number      int64  `json:"number"`
	// Source is how it was made: upload, image, config, rollback, restart
	// or promote.
	Source string    `json:"source"`
	LiveAt time.Time `json:"live_at"`
}

// ErrorChanges is how many of an org's open error issues changed since a
// person last looked at them: new, came back or began to spike.
type ErrorChanges struct {
	SeenAt  *time.Time `json:"seen_at,omitempty" doc:"When you last opened the Errors page with nothing picked; absent if never, and for a token of no one"`
	Since   time.Time  `json:"since" doc:"What changes count from: seen_at, or 24 hours ago without one"`
	Changes int        `json:"changes"`
}
