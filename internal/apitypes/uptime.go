package apitypes

import "time"

// Uptime checks (ADR 0055): a URL on one of a service's domains, probed
// from another server, or an organization's outside check of a site
// outside Dock, for status pages.

// UptimeState is what a check's latest probes say.
type UptimeState string

// Uptime states. A check is down after its failures_before_down failed
// probes in a row (confirmed from a second server when it may be), up
// after a successful one; unknown until then.
const (
	UptimeUp      UptimeState = "up"
	UptimeDown    UptimeState = "down"
	UptimeUnknown UptimeState = "unknown"
)

// AddUptimeCheckRequest adds an uptime check to a service, or an outside
// check to an organization.
type AddUptimeCheckRequest struct {
	// URL is http:// or https:// on one of the service's domains, any
	// path; for an outside check, any public site on ports 80 and 443.
	URL string `json:"url" minLength:"1" maxLength:"2048" example:"https://shop.example.com/health"`
	// ExpectStatus is the status that means up: a code, or 2xx or 3xx for
	// any code of the class. Default 200.
	ExpectStatus string `json:"expect_status,omitempty" pattern:"^([1-5][0-9][0-9]|2xx|3xx)$" doc:"A status code, or 2xx or 3xx; default 200"`
	// IntervalSeconds is how often it is probed: 30 (60 for an outside
	// check) to 3600, default 60.
	IntervalSeconds int `json:"interval_seconds,omitempty" minimum:"0" maximum:"3600" doc:"30 to 3600 (outside checks 60 to 3600); default 60"`
	// TimeoutSeconds bounds a probe: 1 to 30 and below the interval,
	// default 10.
	TimeoutSeconds int `json:"timeout_seconds,omitempty" minimum:"0" maximum:"30" doc:"1 to 30, below the interval; default 10"`
	CheckSettings
}

// CheckSettings are when a check counts as down (ADR 0055, "Confirmed
// downtime"). In a request, a field left out keeps its default (when
// adding) or its value (when changing).
type CheckSettings struct {
	// FailuresBeforeDown failed probes in a row make the check down: 1
	// to 10, default 3.
	FailuresBeforeDown int `json:"failures_before_down,omitempty" minimum:"0" maximum:"10" doc:"Failed probes in a row before down, 1 to 10; default 3"`
	// RetrySeconds is how soon a probe is repeated after a failure, until
	// the check is down or answers: 10 to 60, default 20.
	RetrySeconds int `json:"retry_seconds,omitempty" minimum:"0" maximum:"60" doc:"Seconds to the next probe after a failure, 10 to 60; default 20"`
	// SlowMs, when set, fails an answer slower than that many
	// milliseconds (below the timeout); 0 (the default) counts a slow
	// answer as up. An answer past the timeout always fails.
	SlowMs *int `json:"slow_ms,omitempty" minimum:"0" maximum:"29999" doc:"Fail answers slower than this many ms; 0 counts slow answers as up (default)"`
	// ConfirmElsewhere repeats the last failing probe from a second
	// server before the check is down; when that one passes, the failure
	// is the prober's (a probe problem), not the site's. Default on; it
	// does nothing where there is no second server.
	ConfirmElsewhere *bool `json:"confirm_elsewhere,omitempty" doc:"Confirm from another server before down; default true"`
}

// UpdateUptimeCheckRequest changes a check in place: at least one field.
// Its history and state are kept.
type UpdateUptimeCheckRequest struct {
	// IntervalSeconds is how often it is probed: 30 to 3600, longer than
	// the check's timeout.
	IntervalSeconds *int `json:"interval_seconds,omitempty" minimum:"30" maximum:"3600" doc:"30 to 3600, longer than the timeout"`
	// ExpectStatus is the status that means up: a code, or 2xx or 3xx.
	ExpectStatus *string `json:"expect_status,omitempty" pattern:"^([1-5][0-9][0-9]|2xx|3xx)$" doc:"A status code, or 2xx or 3xx"`
	// TimeoutSeconds bounds a probe: 1 to 30 and below the interval.
	TimeoutSeconds *int `json:"timeout_seconds,omitempty" minimum:"1" maximum:"30" doc:"1 to 30, below the interval"`
	CheckSettings
}

// UptimeCheck is a check with its latest results.
type UptimeCheck struct {
	ID              int64     `json:"id"`
	URL             string    `json:"url"`
	ExpectStatus    string    `json:"expect_status" example:"200"`
	IntervalSeconds int       `json:"interval_seconds"`
	TimeoutSeconds  int       `json:"timeout_seconds"`
	CreatedAt       time.Time `json:"created_at"`
	CreatedBy       string    `json:"created_by"`
	// Auto: Dock added it for a verified domain (ADR 0059). It goes when
	// the domain does; a user may remove it like any other.
	Auto bool `json:"auto"`
	// FailuresBeforeDown, RetrySeconds, SlowMs (0: slow counts as up) and
	// ConfirmElsewhere are when it counts as down (CheckSettings).
	FailuresBeforeDown int  `json:"failures_before_down"`
	RetrySeconds       int  `json:"retry_seconds"`
	SlowMs             int  `json:"slow_ms"`
	ConfirmElsewhere   bool `json:"confirm_elsewhere"`
	// ConfirmFrom is the server a failing probe is repeated from before
	// the check is down; ConfirmUnavailable says why there is none.
	ConfirmFrom        string `json:"confirm_from,omitempty"`
	ConfirmUnavailable string `json:"confirm_unavailable,omitempty"`
	// State is unknown until the first probes after the daemon started.
	State UptimeState `json:"state" enum:"up,down,unknown"`
	// Server probes it now: another server than the service's when one
	// is online, else the control plane's.
	Server string `json:"server"`
	// LastProbe is the latest probe since the daemon started.
	LastProbe *UptimeProbe `json:"last_probe,omitempty"`
	// Uptime is the percentage of probes that were up over 24 hours, 7
	// days and 30 days; absent for a window without probes. Only probes
	// of a confirmed down count as down: a blip's count as up.
	Uptime24h *float64 `json:"uptime_24h,omitempty"`
	Uptime7d  *float64 `json:"uptime_7d,omitempty"`
	Uptime30d *float64 `json:"uptime_30d,omitempty"`
	// Series is the last 24 hours in 30-minute buckets, oldest first:
	// always 48, a bucket without probes has total 0.
	Series []UptimeBucket `json:"series"`
	// Incidents are the check's newest uptime_down alerts, newest first
	// (at most 5).
	Incidents []UptimeIncident `json:"incidents"`
	// History is the check's newest downs, blips and probe problems,
	// newest first (at most 10): a down from its first failure until it
	// answered again, and the failures that never made it down.
	History []UptimeEvent `json:"history"`
	// UsedBy, for an outside check, is the status page components that
	// show it, by page and name. Removing the check drops it from
	// them.
	UsedBy []UptimeCheckUse `json:"used_by,omitempty"`
}

// UncheckedDomains is a service's verified domains without an uptime
// check.
type UncheckedDomains struct {
	// Hostnames serve the service and have no check; redirects and
	// wildcards aren't listed.
	Hostnames []string `json:"hostnames"`
	// Full says which limit is reached, the service's or its
	// organization's, and where to remove a check; empty while more fit.
	Full string `json:"full,omitempty"`
}

// UptimeCheckUse is a status page component an outside check feeds.
type UptimeCheckUse struct {
	// Page is the status page's slug.
	Page      string `json:"page"`
	Component string `json:"component"`
}

// UptimeProbe is one probe's result.
type UptimeProbe struct {
	At time.Time `json:"at"`
	Up bool      `json:"up"`
	// Status is the answer's code; 0 when none came.
	Status    int    `json:"status,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
	// Server is the server that probed.
	Server string `json:"server"`
}

// UptimeBucket is a check's probes in one interval.
type UptimeBucket struct {
	At    time.Time `json:"at"`
	Up    int       `json:"up"`
	Total int       `json:"total"`
}

// UptimeIncident is a time a check was down: its alert.
type UptimeIncident struct {
	AlertID    int64      `json:"alert_id"`
	Message    string     `json:"message,omitempty"`
	OpenedAt   time.Time  `json:"opened_at"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
}

// UptimeEventKind is what an UptimeEvent was.
type UptimeEventKind string

// Uptime event kinds. A down: confirmed downtime, the only kind that
// counts. A blip: failed probes that stopped before the check was down.
// A probe problem: the probes failed until a second server's passed, so
// the failure was the prober's side, not the site's.
const (
	UptimeDownEvent    UptimeEventKind = "down"
	UptimeBlip         UptimeEventKind = "blip"
	UptimeProbeProblem UptimeEventKind = "probe_problem"
)

// UptimeEvent is a check's down, or failures of it that never counted
// as down; blips and probe problems close together are one event
// (Count).
type UptimeEvent struct {
	Kind      UptimeEventKind `json:"kind" enum:"down,blip,probe_problem"`
	StartedAt time.Time       `json:"started_at"`
	// EndedAt is absent while a down lasts.
	EndedAt *time.Time `json:"ended_at,omitempty"`
	Count   int        `json:"count"`
	Error   string     `json:"error,omitempty"`
	// Server probed; Other, for a probe problem, is the server whose
	// probe passed.
	Server string `json:"server"`
	Other  string `json:"other,omitempty"`
}

// ServiceUptime sums up a service's uptime checks in overviews.
type ServiceUptime struct {
	// Checks is how many checks the service has.
	Checks int `json:"checks"`
	// State is down when any check is down, up when every check that has
	// been probed is up, unknown otherwise.
	State UptimeState `json:"state" enum:"up,down,unknown"`
	// Uptime24h is the percentage of the checks' probes that were up in
	// the last 24 hours; absent without probes.
	Uptime24h *float64 `json:"uptime_24h,omitempty"`
}

// UptimeUpdate is a check whose state changed (up or down), in an
// uptime event, which names its project, environment and service; none
// for an outside check.
type UptimeUpdate struct {
	ID        int64        `json:"id"`
	State     UptimeState  `json:"state" enum:"up,down,unknown"`
	LastProbe *UptimeProbe `json:"last_probe,omitempty"`
	// History: a blip or probe problem was recorded, so the check's
	// history changed (the state may be the same).
	History bool `json:"history,omitempty"`
}
