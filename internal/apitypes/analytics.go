package apitypes

import "time"

// AnalyticsStatus is Dock Analytics' state (ADR 0037), for operators:
// which server runs the store and whether it answers.
type AnalyticsStatus struct {
	// Enabled is set once analytics was turned on: the store runs and
	// every server's events are forwarded to it.
	Enabled bool `json:"enabled"`
	// Server runs the store: the control plane's own server by default.
	Server       string `json:"server"`
	ServerOnline bool   `json:"server_online"`
	// StoreRunning says the store answered just now; StoreVersion,
	// Events and StoreBytes are what it said.
	StoreRunning bool   `json:"store_running"`
	StoreVersion string `json:"store_version,omitempty"`
	Events       int64  `json:"events"`
	StoreBytes   int64  `json:"store_bytes"`
	// GeoIP is the location database's month, empty before the first
	// download.
	GeoIP string `json:"geoip,omitempty"`
	// Starting says the store is being started: its binary may be
	// downloading. Reading the status starts a store that should run
	// but doesn't answer.
	Starting bool `json:"starting,omitempty"`
	// MovingTo is the server the store is moving to, with its data,
	// while it moves.
	MovingTo string `json:"moving_to,omitempty"`
	// Error is why the store last failed to start, or a move failed, and
	// what to do; empty once it starts. While the version before an
	// update that failed still answers, it says that instead, and the
	// daemon's log has the reason.
	Error string `json:"error,omitempty"`
}

// GeoAttribution credits the location data wherever locations appear
// (DB-IP's IP to City Lite, CC BY 4.0).
const GeoAttribution = "IP Geolocation by DB-IP"

// SetAnalyticsServerRequest picks the analytics server.
type SetAnalyticsServerRequest struct {
	// Server is a server's name; empty is the control plane's server.
	Server string `json:"server" doc:"The server the analytics store runs on; empty for the control plane's own"`
	// StartEmpty moves the store even though the old server is offline:
	// the new store starts empty, and the old one goes when its server
	// is back.
	StartEmpty bool `json:"start_empty,omitempty" doc:"Move even though the old analytics server is offline: the new store starts empty"`
}

// Site is a set of hostnames in one environment whose visits Dock
// Analytics counts together (ADR 0037). Its history follows a hostname
// when the hostname's domain moves to another service.
type Site struct {
	Name        string `json:"name"`
	Environment string `json:"environment"`
	// Service is the service whose analytics it is (ADR 0104).
	Service string `json:"service"`
	// Hostnames are the ones it counts: the service's domains that don't
	// redirect.
	Hostnames []SiteHostname `json:"hostnames"`
	Archived  bool           `json:"archived"`
	CreatedAt time.Time      `json:"created_at"`
	// Settings are in effect: the site's own, or the install's defaults.
	Settings SiteSettings `json:"settings"`
	// Overrides are the settings the site sets itself.
	Overrides SiteSettings `json:"overrides"`
	// PublicURLs are where its public dashboard is, while it has one.
	PublicURLs []string `json:"public_urls,omitempty"`
	// Privacy is what the settings in effect mean for consent.
	Privacy SitePrivacy `json:"privacy"`
}

// Consent modes: what a site's script holds back until the page calls
// dock.consent(true) (ADR 0085).
const (
	// ConsentNone runs everything at load, for sites that load the
	// script only after their own consent banner.
	ConsentNone = "none"
	// ConsentReplay runs the cookieless basics at load and holds session
	// replay back: the default.
	ConsentReplay = "replay"
	// ConsentAll sends nothing before consent.
	ConsentAll = "all"
)

// Consent labels of a PrivacyFeature.
const (
	// PrivacyNotNeeded runs without the visitor's consent.
	PrivacyNotNeeded = "not_needed"
	// PrivacyAfterConsent needs consent and waits for it.
	PrivacyAfterConsent = "after_consent"
	// PrivacyNeedsConsent needs consent but runs at load.
	PrivacyNeedsConsent = "needs_consent"
)

// SitePrivacy is what a site's settings mean for cookies and consent
// (ADR 0085): a line for the site and each thing it collects. Not legal
// advice; the UI, CLI and MCP show the same words.
type SitePrivacy struct {
	// NeedsConsent is set when something that needs the visitor's consent
	// runs before the page gives it.
	NeedsConsent bool   `json:"needs_consent"`
	Summary      string `json:"summary" doc:"The site's status in a line"`
	Detail       string `json:"detail,omitempty" doc:"What the summary leaves out"`
	// Features are what the site collects, each with its consent label.
	// Every one belongs in the site's privacy policy.
	Features []PrivacyFeature `json:"features"`
}

// PrivacyFeature is one thing a site collects and whether it needs the
// visitor's consent.
type PrivacyFeature struct {
	Name    string `json:"name"`
	Consent string `json:"consent" enum:"not_needed,after_consent,needs_consent"`
	Why     string `json:"why"`
}

// OrgSite is a site in the organization's list (the Analytics area),
// with its project and its numbers over the list's range.
type OrgSite struct {
	Project string `json:"project"`
	Site    Site   `json:"site"`
	// Overview is its totals over the range and Previous over the range
	// before it; both absent while the analytics store can't be reached.
	Overview *AnalyticsOverview `json:"overview,omitempty"`
	Previous *AnalyticsOverview `json:"previous,omitempty"`
	// Series is its visitors and page views per hour (per day over 30d),
	// every bucket of the range, zero where nothing was counted.
	Series []AnalyticsPoint `json:"series,omitempty"`
}

// SiteHostname is a hostname a site counts and the service it serves.
type SiteHostname struct {
	Hostname string `json:"hostname"`
	Service  string `json:"service,omitempty"`
}

// SiteSettings are a site's settings (ADR 0037). In Site.Settings every
// field is set; in overrides and in requests, nil means "the default".
type SiteSettings struct {
	Consent             *string            `json:"consent,omitempty" enum:"none,replay,all" doc:"What waits for the visitor's consent (dock.consent(true) in the page): replay (the default), all, or none for sites that load the script only after consent"`
	Replay              *bool              `json:"replay,omitempty" doc:"Record sessions (phase A3); off by default"`
	ReplaySampleRate    *int               `json:"replay_sample_rate,omitempty" minimum:"1" maximum:"100" doc:"Percent of page loads recorded"`
	MaskAllText         *bool              `json:"mask_all_text,omitempty" doc:"Mask all text in replays; field values are always masked"`
	ErrorsAndVitals     *bool              `json:"errors_and_vitals,omitempty" doc:"Collect errors and Web Vitals (phase A2)"`
	RememberVisitors    *bool              `json:"remember_visitors,omitempty" doc:"Recognise a visitor across the days of a year (a yearly hash of their address and browser; nothing stored on the device), for the Users and Retention views; off by default"`
	AutoScript          *bool              `json:"auto_script,omitempty" doc:"Dock adds the analytics script to the site's pages; off, or with consent none, the pages load /_dock/a/s.js themselves"`
	EventRetentionDays  *int               `json:"event_retention_days,omitempty" minimum:"1" maximum:"3650" doc:"Days raw events are kept; daily totals stay"`
	ReplayRetentionDays *int               `json:"replay_retention_days,omitempty" minimum:"1" maximum:"3650"`
	ErrorRetentionDays  *int               `json:"error_retention_days,omitempty" minimum:"1" maximum:"3650"`
	ExcludedPaths       *[]string          `json:"excluded_paths,omitempty" maxItems:"50" doc:"Paths not counted; * matches any run of characters"`
	IgnoredIPs          *[]string          `json:"ignored_ips,omitempty" maxItems:"50" doc:"Addresses or CIDR ranges whose visits aren't counted"`
	Downloads           *[]string          `json:"downloads,omitempty" maxItems:"20" doc:"Paths whose requests count as a download event from any client, curl and wget too (no script runs for them), e.g. /install.sh; * matches any run of characters"`
	Public              *bool              `json:"public,omitempty" doc:"A public, read-only dashboard (phase A4): at stats-<site>-<random>.<base domain> and public_domain"`
	PublicDomain        *string            `json:"public_domain,omitempty" maxLength:"253" doc:"A domain of your own for the public dashboard, e.g. stats.example.com; empty for none. Per site, not a default"`
	PublicErrors        *bool              `json:"public_errors,omitempty" doc:"Show error groups (type, message, count; no stack traces) on the public dashboard"`
	Crawlers            *map[string]string `json:"crawlers,omitempty" doc:"What Dock's proxy does with bots, by kind (ai-training, ai-search, ai-agent, search, seo, preview, monitor, scanner, automation, client) or by company (OpenAI, Meta...): allow, slow (60 requests a minute, then 429) or block (403; /robots.txt is still served). A company's rule wins over its bots' kind's"`
}

// UpdateSiteRequest renames a site or changes its settings.
type UpdateSiteRequest struct {
	Name     string       `json:"name,omitempty" doc:"A new name"`
	Settings SiteSettings `json:"settings,omitzero" doc:"Settings to set on the site"`
	// Reset names settings (their JSON names) to set back to the default.
	Reset []string `json:"reset,omitempty"`
}

// MoveSiteRequest names the service a site moves to (ADR 0104).
type MoveSiteRequest struct {
	Project     string `json:"project,omitempty" doc:"The service's project; empty for the site's own"`
	Environment string `json:"environment" minLength:"1"`
	Service     string `json:"service" minLength:"1"`
}

// SiteStats is a site's dashboard for a range: the numbers, the previous
// period's, the series and the top values of the dashboard's dimensions,
// and what happened (deploys, moves) for the chart's markers.
type SiteStats struct {
	Site     string            `json:"site"`
	From     int64             `json:"from" doc:"Unix ms"`
	To       int64             `json:"to" doc:"Unix ms"`
	Bucket   string            `json:"bucket" enum:"hour,day"`
	Overview AnalyticsOverview `json:"overview"`
	Previous AnalyticsOverview `json:"previous"`
	Series   []AnalyticsPoint  `json:"series"`
	// Breakdowns are keyed by dimension (page, referrer, country, ...).
	Breakdowns map[string][]AnalyticsRow `json:"breakdowns"`
	Markers    []SiteMarker              `json:"markers"`
	// Outages are when the service's uptime checks saw it down.
	Outages []SiteOutage `json:"outages"`
	// StoreOnline is false while the analytics store can't be reached;
	// the numbers are then empty and events wait on each server.
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
	// Notice says what the numbers leave out: filters over a range
	// reaching past the site's event retention see only what is kept.
	Notice string `json:"notice,omitempty"`
	// Missed is about how many visitors the analytics script didn't
	// count (blocked, or left before it loaded): the pages browsers
	// loaded at the proxy past the script's page loads, in visitors.
	// 0 when it isn't known: with filters, past the proxy's 30 days of
	// counts, or with too few page loads.
	Missed int64 `json:"missed,omitempty" doc:"about how many visitors the script didn't count; 0 when unknown"`
}

// AnalyticsOverview is a range's headline numbers.
type AnalyticsOverview struct {
	Visitors   int64   `json:"visitors"`
	Pageviews  int64   `json:"pageviews"`
	Sessions   int64   `json:"sessions"`
	BounceRate float64 `json:"bounce_rate"`
	DurationMS int64   `json:"duration_ms"`
	Events     int64   `json:"events"`
}

// AnalyticsPoint is one bucket of a series; T is its start (Unix ms).
type AnalyticsPoint struct {
	T         int64 `json:"t"`
	Visitors  int64 `json:"visitors"`
	Pageviews int64 `json:"pageviews"`
}

// AnalyticsRow is one value of a breakdown. Value is what a filter on the
// dimension takes; Label names it where the value is an ID (services and
// releases: "web", "web r3").
type AnalyticsRow struct {
	Value    string `json:"value"`
	Label    string `json:"label,omitempty"`
	Visitors int64  `json:"visitors"`
	Count    int64  `json:"count"`
}

// SiteMarker is something that happened to a site, for its charts.
type SiteMarker struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind" enum:"deploy,added,moved,removed"`
	Message string    `json:"message"`
}

// SiteCalendar is what the date picker marks on its calendar and offers
// as ranges: the releases of the site's service that went live in a
// range and the outages its uptime checks saw there, and the latest
// releases that went live, whenever that was.
type SiteCalendar struct {
	Releases []CalendarRelease `json:"releases"`
	Outages  []SiteOutage      `json:"outages"`
	// Latest are the three newest releases that went live, newest first.
	Latest []CalendarRelease `json:"latest"`
}

// CalendarRelease is a release of the site's service and when it went
// live.
type CalendarRelease struct {
	Number int64     `json:"number"`
	At     time.Time `json:"at"`
}

// SiteOutage is a span the site's uptime checks saw its service down,
// for a band on the chart (ADR 0119). To is null while it lasts.
type SiteOutage struct {
	From time.Time  `json:"from"`
	To   *time.Time `json:"to"`
}

// SiteReleases sets the time after each of the latest releases of a
// site's service against as long a time before it (ADR 0119).
type SiteReleases struct {
	Site        string `json:"site"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	// Goals says the site has goals, so goal rates count.
	Goals bool `json:"goals"`
	// Releases are newest first.
	Releases    []SiteRelease `json:"releases"`
	StoreOnline bool          `json:"store_online"`
	StoreError  string        `json:"store_error,omitempty"`
}

// SiteRelease is one release's comparison: After runs from when it went
// live until the next release, now or a week later, whichever is first;
// Before is as long, up to when it went live.
type SiteRelease struct {
	Number  int64     `json:"number"`
	Source  string    `json:"source"`
	Commit  string    `json:"commit,omitempty"`
	Message string    `json:"message,omitempty"`
	At      time.Time `json:"at"`
	// Active is the release serving now.
	Active   bool          `json:"active"`
	WindowMS int64         `json:"window_ms"`
	Before   ReleaseCounts `json:"before"`
	After    ReleaseCounts `json:"after"`
	// Verdict weighs the changes not down to chance: worse or better when
	// they all go one way, mixed when they don't, same when none is
	// clear, early while either side has too few sessions to tell.
	Verdict string `json:"verdict" enum:"better,worse,mixed,same,early"`
	// Changes are the clear ones, worse first.
	Changes []ReleaseChange `json:"changes"`
}

// ReleaseCounts are one side of a release's comparison.
type ReleaseCounts struct {
	Visitors   int64   `json:"visitors"`
	Sessions   int64   `json:"sessions"`
	BounceRate float64 `json:"bounce_rate"`
	// GoalRate is the share of visitors who reached any of the site's
	// goals; 0 without goals.
	GoalRate float64 `json:"goal_rate"`
	// LCPMs is the 75th percentile of the largest contentful paint, -1
	// without samples.
	LCPMs      float64 `json:"lcp_ms"`
	LCPSamples int64   `json:"lcp_samples"`
}

// ReleaseChange is a clear change in one of a release's numbers.
type ReleaseChange struct {
	Metric string `json:"metric" enum:"bounce_rate,goal_rate,lcp"`
	Worse  bool   `json:"worse"`
}

// SiteBreakdown is the top values of one dimension.
type SiteBreakdown struct {
	Dimension string         `json:"dimension"`
	Rows      []AnalyticsRow `json:"rows"`
}

// SiteLive is what a site's live view shows: visitors seen in the last
// five minutes and the latest events, newest first.
type SiteLive struct {
	Visitors int         `json:"visitors"`
	Recent   []LiveVisit `json:"recent"`
}

// LiveVisit is one recent event.
type LiveVisit struct {
	At       time.Time `json:"at"`
	Kind     string    `json:"kind" enum:"pageview,event,outbound"`
	Path     string    `json:"path"`
	Name     string    `json:"name,omitempty"`
	Hostname string    `json:"hostname"`
	Referrer string    `json:"referrer,omitempty"`
	Country  string    `json:"country,omitempty"`
	City     string    `json:"city,omitempty"`
	Browser  string    `json:"browser,omitempty"`
	OS       string    `json:"os,omitempty"`
	Device   string    `json:"device,omitempty"`
}

// SiteErrors is a site's error groups seen in a range, the most frequent
// first (ADR 0037, phase A2).
type SiteErrors struct {
	Site   string       `json:"site"`
	From   int64        `json:"from" doc:"Unix ms"`
	To     int64        `json:"to" doc:"Unix ms"`
	Bucket string       `json:"bucket" enum:"hour,day"`
	Groups []ErrorGroup `json:"groups"`
	// Series is every error per bucket, Summary the range's totals and
	// Previous the period before's; Markers are the deploys and hostname
	// changes in the range.
	Series   []CountPoint `json:"series"`
	Summary  ErrorSummary `json:"summary"`
	Previous ErrorSummary `json:"previous"`
	Markers  []SiteMarker `json:"markers"`
	// Collecting is the site's errors_and_vitals setting: whether its
	// script reports errors and Web Vitals.
	Collecting  bool   `json:"collecting"`
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// ErrorSummary is a range's errors in all: how many, the sessions and
// visitors (about 2% off) that met one, the groups they fall in and how
// many of those first appeared in the range.
type ErrorSummary struct {
	Errors    int64 `json:"errors"`
	Sessions  int64 `json:"sessions"`
	Visitors  int64 `json:"visitors"`
	Groups    int64 `json:"groups"`
	NewGroups int64 `json:"new_groups"`
	// SessionShare is Sessions over the range's sessions, 0 to 1.
	SessionShare float64 `json:"session_share"`
}

// ErrorGroup is errors with the same type, message and top frame. Counts,
// last seen and the message (the latest) are in the range; first seen
// and first release are the group's first error ever.
type ErrorGroup struct {
	Group   string `json:"group" doc:"The group's fingerprint, 16 hex digits"`
	Type    string `json:"type"`
	Message string `json:"message"`
	Frame   string `json:"frame" doc:"The top stack frame: function and script, without line or content hash"`
	Count   int64  `json:"count"`
	// Sessions and Visitors are how many met it at least once.
	Sessions  int64     `json:"sessions"`
	Visitors  int64     `json:"visitors"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	// FirstRelease is the release that served the first one ("web r41").
	FirstRelease string       `json:"first_release,omitempty"`
	Series       []CountPoint `json:"series,omitempty"`
}

// CountPoint is one bucket of a count; T is its start (Unix ms).
type CountPoint struct {
	T     int64 `json:"t"`
	Count int64 `json:"count"`
}

// SiteError is one error group in a range: its latest stack, where it
// happened, and its latest occurrences.
type SiteError struct {
	Site   string `json:"site"`
	From   int64  `json:"from" doc:"Unix ms"`
	To     int64  `json:"to" doc:"Unix ms"`
	Bucket string `json:"bucket" enum:"hour,day"`
	ErrorGroup
	Stack    string            `json:"stack"`
	Pages    []AnalyticsRow    `json:"pages"`
	Browsers []AnalyticsRow    `json:"browsers"`
	OS       []AnalyticsRow    `json:"os"`
	Devices  []AnalyticsRow    `json:"devices"`
	Releases []AnalyticsRow    `json:"releases"`
	Recent   []ErrorOccurrence `json:"recent"`
}

// ErrorOccurrence is one error as a visitor met it.
type ErrorOccurrence struct {
	At             time.Time `json:"at"`
	Path           string    `json:"path"`
	Browser        string    `json:"browser,omitempty"`
	BrowserVersion string    `json:"browser_version,omitempty"`
	OS             string    `json:"os,omitempty"`
	Device         string    `json:"device,omitempty"`
	Country        string    `json:"country,omitempty"`
	Release        string    `json:"release,omitempty" doc:"The release that served the page (\"web r41\")"`
	// Session is the visit's ID, empty when the error came without a page
	// view to tie it to.
	Session string `json:"session,omitempty"`
	// Replay is a recording of the visit at the time, empty when it wasn't
	// recorded.
	Replay string `json:"replay,omitempty"`
}

// SiteVitals is a site's Web Vitals in a range: over all page loads, by
// the dimensions asked for, and one metric over time (ADR 0037, phase
// A2). A vital with no samples has p75 -1.
type SiteVitals struct {
	Site   string    `json:"site"`
	From   int64     `json:"from" doc:"Unix ms"`
	To     int64     `json:"to" doc:"Unix ms"`
	Bucket string    `json:"bucket" enum:"hour,day"`
	All    VitalsRow `json:"all"`
	// Breakdowns are keyed by dimension (page, device, ...), the most
	// page loads first.
	Breakdowns map[string][]VitalsRow `json:"breakdowns"`
	// Metric is the vital Series charts; Series has its buckets with
	// samples.
	Metric string       `json:"metric,omitempty" enum:"lcp,inp,cls,fcp,ttfb,"`
	Series []VitalPoint `json:"series"`
	// Markers are the deploys and hostname changes in the range.
	Markers []SiteMarker `json:"markers"`
	// Thresholds are each vital's good and poor limits, keyed lcp, inp,
	// cls, fcp, ttfb.
	Thresholds  map[string]VitalThreshold `json:"thresholds"`
	Collecting  bool                      `json:"collecting"`
	StoreOnline bool                      `json:"store_online"`
	StoreError  string                    `json:"store_error,omitempty"`
}

// VitalsRow is every vital over a set of page loads. Label names Value
// where it is an ID (services and releases).
type VitalsRow struct {
	Value string    `json:"value"`
	Label string    `json:"label,omitempty"`
	Loads int64     `json:"loads"`
	LCP   VitalStat `json:"lcp"`
	INP   VitalStat `json:"inp"`
	CLS   VitalStat `json:"cls"`
	FCP   VitalStat `json:"fcp"`
	TTFB  VitalStat `json:"ttfb"`
}

// VitalStat is one vital over some page loads: its 75th percentile, how
// many loads measured it, and (over all page loads, not in breakdowns)
// how many of those were good and poor.
type VitalStat struct {
	P75     float64 `json:"p75" doc:"Milliseconds; the layout shift score for CLS; -1 without samples"`
	Samples int64   `json:"samples"`
	Good    int64   `json:"good"`
	Poor    int64   `json:"poor"`
}

// VitalPoint is one vital's 75th percentile in a bucket; T is its start
// (Unix ms).
type VitalPoint struct {
	T       int64   `json:"t"`
	P75     float64 `json:"p75"`
	Samples int64   `json:"samples"`
}

// VitalThreshold is a vital's limits: good is at most Good, poor over Poor.
type VitalThreshold struct {
	Good float64 `json:"good"`
	Poor float64 `json:"poor"`
}

// SiteReplays is a site's session replays that began in a range, newest
// first (ADR 0037, phase A3).
type SiteReplays struct {
	Site    string   `json:"site"`
	From    int64    `json:"from" doc:"Unix ms"`
	To      int64    `json:"to" doc:"Unix ms"`
	Replays []Replay `json:"replays"`
	// Recording is the site's replay setting, and SampleRate the percent
	// of page loads recorded.
	Recording  bool `json:"recording"`
	SampleRate int  `json:"sample_rate"`
	// WaitsForConsent says recording starts only on pages that call
	// dock.consent(true) (consent mode replay or all).
	WaitsForConsent bool   `json:"waits_for_consent"`
	StoreOnline     bool   `json:"store_online"`
	StoreError      string `json:"store_error,omitempty"`
}

// Replay is a visitor's recorded page loads with no gap over 30 minutes,
// which play as one.
type Replay struct {
	ID        string    `json:"id" doc:"The replay's first page load, 16 hex digits"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Segments  int       `json:"segments" doc:"Page loads recorded"`
	EntryPath string    `json:"entry_path"`
	ExitPath  string    `json:"exit_path"`
	Country   string    `json:"country,omitempty"`
	Browser   string    `json:"browser,omitempty"`
	OS        string    `json:"os,omitempty"`
	Device    string    `json:"device,omitempty"`
	Release   string    `json:"release,omitempty" doc:"The release that served its first page (\"web r41\")"`
	Errors    int64     `json:"errors"`
	Events    int64     `json:"events" doc:"Custom events"`
	Bytes     int64     `json:"bytes"`
	// Marks are its page views and errors in order (at most 50), for a
	// list to draw its shape; lists only.
	Marks []ReplayMark `json:"marks,omitempty"`
}

// ReplayMark is a page view or an error during a replay.
type ReplayMark struct {
	T    int64  `json:"t" doc:"Unix ms"`
	Kind string `json:"kind" enum:"pageview,error"`
	// Name is an error's type.
	Name string `json:"name,omitempty"`
}

// ReplayDetail is one replay: its page loads, whose rrweb events are at
// .../replays/{replay}/segments/{segment}, and its timeline.
type ReplayDetail struct {
	Site string `json:"site"`
	Replay
	SegmentList []ReplaySegment `json:"segment_list"`
	Timeline    []TimelineItem  `json:"timeline"`
}

// ReplaySegment is one recorded page load. Add Skew to its rrweb events'
// times for the server's clock, which Start, End and the timeline use.
type ReplaySegment struct {
	ID     string    `json:"id"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Path   string    `json:"path"`
	SkewMS int64     `json:"skew_ms"`
	Bytes  int64     `json:"bytes"`
}

// TimelineItem is a page view, custom event or error during a replay.
type TimelineItem struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind" enum:"pageview,event,error"`
	Path string    `json:"path"`
	Name string    `json:"name,omitempty" doc:"An event's name, or an error's type and message"`
	// Group is an error's group, for its page.
	Group string `json:"group,omitempty"`
}

// GoalStep is what a goal or a funnel step matches: a page (a path,
// * matching any run of characters) or a custom event (its name).
type GoalStep struct {
	Kind  string `json:"kind" enum:"page,event"`
	Match string `json:"match" maxLength:"200" example:"/pricing"`
}

// CreateGoalRequest adds a goal to a site.
type CreateGoalRequest struct {
	Name string `json:"name" minLength:"1" maxLength:"60"`
	GoalStep
}

// Goal is a site's goal and, in a range, its conversions: the visitors
// and sessions that reached it (about 2% off) and how often it happened.
// Rate is Visitors over the range's visitors.
type Goal struct {
	Name string `json:"name"`
	GoalStep
	Visitors int64   `json:"visitors"`
	Sessions int64   `json:"sessions"`
	Count    int64   `json:"count"`
	Rate     float64 `json:"rate" doc:"0 to 1"`
}

// SiteGoals is a site's goals with their conversions in a range (ADR
// 0037, phase A4).
type SiteGoals struct {
	Site        string `json:"site"`
	From        int64  `json:"from" doc:"Unix ms"`
	To          int64  `json:"to" doc:"Unix ms"`
	Visitors    int64  `json:"visitors"`
	Goals       []Goal `json:"goals"`
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// CreateFunnelRequest adds a funnel to a site: 2 to 8 steps a session
// takes in order.
type CreateFunnelRequest struct {
	Name  string     `json:"name" minLength:"1" maxLength:"60"`
	Steps []GoalStep `json:"steps" minItems:"2" maxItems:"8"`
}

// Funnel is a site's funnel.
type Funnel struct {
	Name  string     `json:"name"`
	Steps []GoalStep `json:"steps"`
}

// SiteFunnel is a funnel over a range: how many sessions reached each
// step after the ones before it.
type SiteFunnel struct {
	Site  string       `json:"site"`
	Name  string       `json:"name"`
	From  int64        `json:"from" doc:"Unix ms"`
	To    int64        `json:"to" doc:"Unix ms"`
	Steps []FunnelStep `json:"steps"`
	// StoreOnline is false while the store can't be reached; the counts
	// are then empty.
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// FunnelStep is one step's sessions and visitors, and the share of the
// first step's sessions that got this far.
type FunnelStep struct {
	GoalStep
	Sessions   int64   `json:"sessions"`
	Visitors   int64   `json:"visitors"`
	Conversion float64 `json:"conversion" doc:"0 to 1, of the first step's sessions"`
}

// PublicStats is a site's public dashboard (ADR 0037, phase A4): only its
// aggregates, for anyone who has the address.
type PublicStats struct {
	Site     string            `json:"site"`
	Range    string            `json:"range" enum:"7d,30d,12m"`
	From     int64             `json:"from" doc:"Unix ms"`
	To       int64             `json:"to" doc:"Unix ms"`
	Overview AnalyticsOverview `json:"overview"`
	Previous AnalyticsOverview `json:"previous"`
	Series   []AnalyticsPoint  `json:"series"`
	// Breakdowns are keyed by page, referrer and country.
	Breakdowns   map[string][]PublicRow `json:"breakdowns"`
	LiveVisitors int                    `json:"live_visitors"`
	// ShowErrors is the site's choice to show its error groups.
	ShowErrors  bool          `json:"show_errors"`
	Errors      []PublicError `json:"errors"`
	StoreOnline bool          `json:"store_online"`
	StoreError  string        `json:"store_error,omitempty"`
	// GeneratedAt is when the numbers were read: a dashboard whose
	// analytics server is offline shows the last ones it had.
	GeneratedAt time.Time `json:"generated_at"`
}

// PublicRow is one value of a public breakdown.
type PublicRow struct {
	Value    string `json:"value"`
	Visitors int64  `json:"visitors"`
	Count    int64  `json:"count"`
}

// PublicError is an error group as a public dashboard shows it: no stack,
// pages or sessions.
type PublicError struct {
	Type     string    `json:"type"`
	Message  string    `json:"message"`
	Count    int64     `json:"count"`
	Visitors int64     `json:"visitors"`
	LastSeen time.Time `json:"last_seen"`
}

// SitePublic is where a site's public dashboard is served and whether
// each address works yet, checked when read.
type SitePublic struct {
	Public    bool            `json:"public"`
	Addresses []PublicAddress `json:"addresses"`
}

// PublicAddress is one of a public dashboard's addresses.
type PublicAddress struct {
	Hostname string `json:"hostname"`
	URL      string `json:"url"`
	// Own is the site's public_domain, not one under Dock's base domain.
	Own          bool         `json:"own"`
	Status       DomainStatus `json:"status" enum:"waiting_for_dns,issuing_certificate,active,error"`
	StatusReason string       `json:"status_reason,omitempty"`
	// DNSRecords point the hostname at Dock; any one of them is enough.
	DNSRecords []DNSRecord `json:"dns_records"`
}

// OrgSiteDefaults are an org's defaults for its new analytics sites (ADR
// 0062): Own is what the org set, Effective that over the platform's
// defaults. A new site starts with Own as its settings; existing sites
// keep theirs.
type OrgSiteDefaults struct {
	Own       SiteSettings `json:"own"`
	Effective SiteSettings `json:"effective"`
}

// TrackingState says whether a site's tracking script works.
type TrackingState string

const (
	// TrackingActive: an event arrived in the last 24 hours.
	TrackingActive TrackingState = "active"
	// TrackingWaiting: no events in 30 days and nothing found wrong.
	TrackingWaiting TrackingState = "waiting"
	// TrackingQuiet: none in 24 hours on a site with little traffic.
	TrackingQuiet TrackingState = "quiet"
	// TrackingStopped: none in 24 hours after a week that averaged ten a
	// day or more.
	TrackingStopped TrackingState = "stopped"
	// TrackingNoScript: a check found no Dock script tag on the page.
	TrackingNoScript TrackingState = "no_script"
	// TrackingWrongHost: the page lives on, or loads the script from, a
	// host without the site's analytics.
	TrackingWrongHost TrackingState = "wrong_host"
	// TrackingBlocked: the page's Content-Security-Policy blocks it.
	TrackingBlocked TrackingState = "blocked"
	// TrackingUnknown: the analytics store can't be read.
	TrackingUnknown TrackingState = "unknown"
)

// SiteTracking is whether a site's tracking script works: from the last
// event, and the newest check of its pages, when one ran.
type SiteTracking struct {
	State       TrackingState `json:"state" enum:"active,waiting,quiet,stopped,no_script,wrong_host,blocked,unknown"`
	LastEventAt *time.Time    `json:"last_event_at,omitempty"`
	// Check is the newest check of the site's pages, kept for a while.
	Check *SiteCheck `json:"check,omitempty"`
	// CheckDue: the site isn't active and has no recent check, so the
	// page runs one (POST .../check) when it opens.
	CheckDue bool `json:"check_due"`
	// StoreError says why the store couldn't be read.
	StoreError string `json:"store_error,omitempty"`
}

// SiteCheck is one check of a site's pages: per hostname, what Dock
// found fetching the page and the script.
type SiteCheck struct {
	At    time.Time       `json:"at"`
	Hosts []SiteCheckHost `json:"hosts"`
}

// SiteCheckHost is the check of one hostname, step by step.
type SiteCheckHost struct {
	Hostname string          `json:"hostname"`
	Steps    []SiteCheckStep `json:"steps"`
}

// SiteCheckStep is one thing a check looked at.
type SiteCheckStep struct {
	Result CheckResult `json:"result" enum:"ok,fail,skip"`
	// Problem names a failure's kind; empty for ok and skip.
	Problem TrackingState `json:"problem,omitempty" enum:",no_script,wrong_host,blocked"`
	Text    string        `json:"text"`
	// Fix is what to do: a tag to add, a command to run.
	Fix string `json:"fix,omitempty"`
}

// CheckResult is how one step of a check went: skip when it couldn't be
// looked at (the page didn't answer).
type CheckResult string

const (
	CheckOK   CheckResult = "ok"
	CheckFail CheckResult = "fail"
	CheckSkip CheckResult = "skip"
)

// SiteBots is what bots did on a site in a range (ADR 0116): the page
// loads left out of its visits, and each known bot's requests at Dock's
// proxy, which counts the crawlers that never run the script too.
type SiteBots struct {
	Site string `json:"site"`
	From int64  `json:"from" doc:"Unix ms"`
	To   int64  `json:"to" doc:"Unix ms"`
	// LeftOut is the page loads left out of visits, by bot, network and
	// reason, most first. Counted per day: a day counts whole when any of
	// it is in the range.
	LeftOut     []BotLeftOut `json:"left_out"`
	LeftOutDays []DayCount   `json:"left_out_days"`
	// Requests is each bot's requests at the proxy to the site's
	// service, most first, counted per hour.
	Requests    []BotRequests `json:"requests"`
	RequestDays []BotDay      `json:"request_days"`
	// Companies are those crawler rules can name, whether or not they
	// sent requests in the range.
	Companies   []string `json:"companies"`
	StoreOnline bool     `json:"store_online"`
	StoreError  string   `json:"store_error,omitempty"`
}

// Bot is a bot Dock recognises by its user agent; ID "other" is one
// isbot's patterns caught that Dock has no name for.
type Bot struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Operator string `json:"operator,omitempty"`
	Kind     string `json:"kind" enum:"ai-training,ai-search,ai-agent,search,seo,preview,monitor,scanner,automation,client,other"`
}

// BotNetwork is a network a bot hit came from: a crawler's or scanner's,
// or a hosting provider's.
type BotNetwork struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Crawler bool   `json:"crawler"`
}

// BotLeftOut is the page loads left out for one bot, network and reason.
type BotLeftOut struct {
	Bot     *Bot        `json:"bot,omitempty"`
	Network *BotNetwork `json:"network,omitempty"`
	Reason  string      `json:"reason" enum:"user_agent,automation,headers,signs,network,hosting,rate,no_page,idle" doc:"user_agent: a bot's user agent; automation: the browser said it was automated; headers: headers every browser sends were missing; signs: weaker signs added up; network: a crawler's or scanner's network; hosting: a hosting provider's network, with signs of automation or no interaction; rate: its address loaded over 120 pages a minute; no_page: its address loaded no page from Dock's proxy before it; idle: a sign of automation, and the page was hidden before any interaction or 5 s in view"`
	Hits    int64       `json:"hits"`
}

// BotRequests is one bot's requests at the proxy and the bytes sent back.
type BotRequests struct {
	Bot      Bot   `json:"bot"`
	Requests int64 `json:"requests"`
	Bytes    int64 `json:"bytes"`
	// Refused and Slowed are the requests the site's crawler rules
	// answered 403 and 429, among Requests.
	Refused int64  `json:"refused"`
	Slowed  int64  `json:"slowed"`
	Action  string `json:"action" enum:"allow,slow,block" doc:"What the site's crawler rules do with this bot now"`
}

// DayCount is a day's count; Day is its start, Unix ms, UTC.
type DayCount struct {
	Day   int64 `json:"day"`
	Count int64 `json:"count"`
}

// BotDay is a day's requests at the proxy: from bots, and all of them.
type BotDay struct {
	Day      int64 `json:"day" doc:"Unix ms, the day's start, UTC"`
	Bots     int64 `json:"bots"`
	Requests int64 `json:"requests"`
}

// SitePlaces is the cities a site's visitors were in, with coordinates,
// for the Globe's map (ADR 0117).
type SitePlaces struct {
	// Places are the cities with most visitors first, at most 1,000.
	// Cities located before Dock kept coordinates are left out.
	Places []Place `json:"places"`
}

// SiteServers is which servers answered a site's visitors, city by
// city, and how fast, for the map's Servers layer (ADR 0118).
type SiteServers struct {
	// Routes are the cities with most visitors first, at most 1,000, each
	// with the server that answered them.
	Routes []Route `json:"routes"`
	// Servers are the servers that answered visitors in the range, most
	// first.
	Servers []SiteServer `json:"servers"`
}

// Route is a city's visitors that one server answered.
type Route struct {
	Country     string  `json:"country" doc:"ISO 3166-1 alpha-2 code"`
	Region      string  `json:"region,omitempty"`
	City        string  `json:"city"`
	Lat         float64 `json:"lat" doc:"Degrees north"`
	Lon         float64 `json:"lon" doc:"Degrees east"`
	Visitors    int64   `json:"visitors"`
	Server      int64   `json:"server" doc:"The server's ID, as in servers"`
	FirstByteMs uint32  `json:"first_byte_ms" doc:"Median wait for a page's first byte, in milliseconds, as visitors' browsers measured it; 0 when none was measured"`
}

// SiteServer is a server that answered a site's visitors.
type SiteServer struct {
	ID int64 `json:"id"`
	// Name is the server's name for platform operators, else "the
	// control plane" or "another server".
	Name        string   `json:"name"`
	Removed     bool     `json:"removed,omitempty" doc:"The server has since been removed"`
	Country     string   `json:"country,omitempty" doc:"Where its public address is, when known"`
	City        string   `json:"city,omitempty"`
	Lat         *float64 `json:"lat,omitempty"`
	Lon         *float64 `json:"lon,omitempty"`
	Visitors    int64    `json:"visitors"`
	FirstByteMs uint32   `json:"first_byte_ms" doc:"Median wait for a page's first byte, in milliseconds; 0 when none was measured"`
}

// Place is a city and its visitors in the range.
type Place struct {
	Country  string  `json:"country" doc:"ISO 3166-1 alpha-2 code"`
	Region   string  `json:"region,omitempty"`
	City     string  `json:"city"`
	Lat      float64 `json:"lat" doc:"Degrees north"`
	Lon      float64 `json:"lon" doc:"Degrees east"`
	Visitors int64   `json:"visitors"`
}

// SiteSessions is a site's visits that began in a range and match its
// filters, newest first.
type SiteSessions struct {
	Site     string        `json:"site"`
	From     int64         `json:"from" doc:"Unix ms"`
	To       int64         `json:"to" doc:"Unix ms"`
	Sessions []SiteSession `json:"sessions"`
	// Next is set when older sessions match too: ask again with before
	// set to it.
	Next        string `json:"next,omitempty" doc:"Set when older sessions match too: pass it as before for the next page"`
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// SiteSession is one visit: a visitor's events with no gap over 30
// minutes.
type SiteSession struct {
	ID      string `json:"id"`
	Visitor string `json:"visitor" doc:"The visitor's daily hash, in decimal"`
	Start   int64  `json:"start" doc:"Its first event, Unix ms"`
	End     int64  `json:"end" doc:"Its last event, Unix ms"`
	Pages   int64  `json:"pages" doc:"Page views"`
	Events  int64  `json:"events" doc:"Custom events"`
	Errors  int64  `json:"errors" doc:"Browser errors"`
	Entry   string `json:"entry" doc:"Its first page"`
	Exit    string `json:"exit" doc:"Its last page"`
	Channel string `json:"channel,omitempty"`
	// Referrer is the site it came from, empty for none.
	Referrer string `json:"referrer,omitempty"`
	Country  string `json:"country,omitempty"`
	Region   string `json:"region,omitempty"`
	City     string `json:"city,omitempty"`
	Browser  string `json:"browser,omitempty"`
	OS       string `json:"os,omitempty"`
	Device   string `json:"device,omitempty"`
	Screen   string `json:"screen,omitempty" doc:"Width x height"`
	// SlowestByteMs is its slowest page's wait for the first byte, 0
	// when none was measured.
	SlowestByteMs uint32 `json:"slowest_byte_ms,omitempty"`
	Goal          bool   `json:"goal" doc:"It reached one of the site's goals"`
	Replay        string `json:"replay,omitempty" doc:"The replay recorded in it"`
}

// SiteSessionEvents is one session's events, oldest first.
type SiteSessionEvents struct {
	Site    string         `json:"site"`
	Session string         `json:"session"`
	Events  []SessionEvent `json:"events"`
}

// SessionEvent is one event of a session.
type SessionEvent struct {
	At    int64  `json:"at" doc:"Unix ms"`
	Kind  string `json:"kind" enum:"pageview,event,outbound,error"`
	Name  string `json:"name,omitempty" doc:"An event's name, an outbound click's address or an error's type"`
	Path  string `json:"path"`
	Props string `json:"props,omitempty" doc:"An event's properties, a JSON object"`
	// FirstByteMs is a page load's wait for its first byte, and Server
	// the server that answered it.
	FirstByteMs uint32 `json:"first_byte_ms,omitempty"`
	Server      string `json:"server,omitempty"`
	Release     string `json:"release,omitempty" doc:"The release that served the page (\"web r41\")"`
}

// SiteJourneys is the paths a site's sessions took through its pages.
type SiteJourneys struct {
	Site     string    `json:"site"`
	From     int64     `json:"from" doc:"Unix ms"`
	To       int64     `json:"to" doc:"Unix ms"`
	Steps    int       `json:"steps"`
	Journeys []Journey `json:"journeys"`
	// Sessions adds up the journeys' sessions.
	Sessions    int64  `json:"sessions"`
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// Journey is a session's first pages, up to the steps asked, and how
// many sessions took them; fewer pages than steps means they left there.
type Journey struct {
	Pages    []string `json:"pages"`
	Sessions int64    `json:"sessions"`
}

// SitePages is a site's pages in a range, the most visited first.
type SitePages struct {
	Site   string     `json:"site"`
	From   int64      `json:"from" doc:"Unix ms"`
	To     int64      `json:"to" doc:"Unix ms"`
	Bucket string     `json:"bucket" enum:"hour,day" doc:"Each page's series' bucket"`
	Pages  []SitePage `json:"pages"`
	// Notice says when the range reaches past the site's event retention,
	// which pages see no further than.
	Notice      string `json:"notice,omitempty"`
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// SitePage is one page in a range.
type SitePage struct {
	Path     string `json:"path"`
	Visitors int64  `json:"visitors" doc:"Exact; with filters an estimate, typically 10% off"`
	Views    int64  `json:"views"`
	Entries  int64  `json:"entries" doc:"Sessions that began on it"`
	Bounces  int64  `json:"bounces" doc:"Sessions that began on it and saw no other page"`
	Exits    int64  `json:"exits" doc:"Views no other page view followed in their session"`
	// TimeOnPageMs is the mean time to the session's next page view, over
	// the views that had one.
	TimeOnPageMs int64 `json:"time_on_page_ms"`
	// LCPMs is the 75th percentile of its Largest Contentful Paint, 0
	// when no page load measured it.
	LCPMs  float64      `json:"lcp_ms,omitempty"`
	Series []CountPoint `json:"series" doc:"Visitors per bucket"`
}

// SiteEvents is a site's custom events in a range, the most frequent
// first.
type SiteEvents struct {
	Site   string      `json:"site"`
	From   int64       `json:"from" doc:"Unix ms"`
	To     int64       `json:"to" doc:"Unix ms"`
	Bucket string      `json:"bucket" enum:"hour,day" doc:"Each event's series' bucket"`
	Events []SiteEvent `json:"events"`
	// Compared is false when the range before couldn't be read: each
	// event's Previous is then unknown, not zero.
	Compared bool   `json:"compared"`
	Notice   string `json:"notice,omitempty"`
	// StoreOnline is false when the analytics store didn't answer.
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// SiteEvent is one custom event in a range.
type SiteEvent struct {
	Name     string `json:"name"`
	Count    int64  `json:"count"`
	Visitors int64  `json:"visitors" doc:"An estimate, typically 10% off"`
	// Previous is its count in the range of the same length just before.
	Previous int64        `json:"previous"`
	Series   []CountPoint `json:"series" doc:"Count per bucket"`
}

// SiteEventProps is how often one custom event carried each value of
// each of its properties in a range, the most frequent first.
type SiteEventProps struct {
	Site        string          `json:"site"`
	Event       string          `json:"event"`
	From        int64           `json:"from" doc:"Unix ms"`
	To          int64           `json:"to" doc:"Unix ms"`
	Props       []SiteEventProp `json:"props"`
	StoreOnline bool            `json:"store_online"`
	StoreError  string          `json:"store_error,omitempty"`
}

// SiteEventProp is one property value of a custom event.
type SiteEventProp struct {
	Key      string `json:"key"`
	Value    string `json:"value" doc:"The value as text"`
	Count    int64  `json:"count"`
	Visitors int64  `json:"visitors" doc:"About 2% off"`
}

// SiteUsers is the people a site saw in a range, the most sessions
// first. A site that remembers visitors knows a person for the UTC year;
// one that doesn't has Daily set, and its people are today's visitors.
type SiteUsers struct {
	Site  string     `json:"site"`
	From  int64      `json:"from" doc:"Unix ms"`
	To    int64      `json:"to" doc:"Unix ms"`
	Daily bool       `json:"daily" doc:"The site doesn't remember visitors: each person is one of today's visitors, whatever the range asked"`
	Users []SiteUser `json:"users"`
	// Notice says when the range reaches past the site's event retention.
	Notice      string `json:"notice,omitempty"`
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// SiteUser is one person in a range.
type SiteUser struct {
	ID        string `json:"id" doc:"The person's hash, 16 hex digits"`
	FirstSeen int64  `json:"first_seen" doc:"Unix ms; as far back as the site's event retention"`
	LastSeen  int64  `json:"last_seen" doc:"Unix ms"`
	Sessions  int64  `json:"sessions" doc:"Sessions that began in the range"`
	Pageviews int64  `json:"pageviews"`
	Channel   string `json:"channel" doc:"How they first came, with first_seen"`
	Country   string `json:"country"`
	City      string `json:"city"`
	Browser   string `json:"browser"`
	OS        string `json:"os"`
	Device    string `json:"device"`
}

// SiteUserDays is the UTC days one person was seen on.
type SiteUserDays struct {
	Site        string  `json:"site"`
	ID          string  `json:"id"`
	From        int64   `json:"from" doc:"Unix ms"`
	To          int64   `json:"to" doc:"Unix ms"`
	Days        []int64 `json:"days" doc:"Each day's start, Unix ms, oldest first"`
	StoreOnline bool    `json:"store_online"`
	StoreError  string  `json:"store_error,omitempty"`
}

// SiteRetention is a site's cohorts in a range, oldest first: the people
// first seen in each day or week, and how many came back in each one
// after. It needs the site to remember visitors; Remembers says whether
// it does.
type SiteRetention struct {
	Site      string       `json:"site"`
	From      int64        `json:"from" doc:"Unix ms"`
	To        int64        `json:"to" doc:"Unix ms"`
	Bucket    string       `json:"bucket" enum:"day,week"`
	Remembers bool         `json:"remembers" doc:"The site remembers visitors; without it there are no cohorts"`
	Cohorts   []SiteCohort `json:"cohorts"`
	// Notice says what limits the cohorts: Remember visitors off, or the
	// event retention.
	Notice      string `json:"notice,omitempty"`
	StoreOnline bool   `json:"store_online"`
	StoreError  string `json:"store_error,omitempty"`
}

// SiteCohort is the people first seen in one day or week.
type SiteCohort struct {
	Start  int64   `json:"start" doc:"The period's start, Unix ms"`
	Size   int64   `json:"size"`
	Active []int64 `json:"active" doc:"How many were seen in the period and each one after, in order; active[0] is size"`
}
