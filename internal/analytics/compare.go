package analytics

// Comparing releases (ADR 0119): the store counts a site's visitors,
// bounces, goal conversions and largest contentful paint over several
// windows in one request, so Dock can set the time after each release
// against the time before it.

// Window is a range of a site's events: [From, To) in Unix ms.
type Window struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// CompareQuery asks for a site's numbers over each of Windows. Goals, if
// any, are what counts as converting: a visitor who reached any of them.
type CompareQuery struct {
	Site    int64      `json:"site"`
	Windows []Window   `json:"windows"`
	Goals   []GoalSpec `json:"goals,omitempty"`
}

// MaxWindows caps a CompareQuery's windows: a before and an after for
// each of the releases a site's Releases table shows.
const MaxWindows = 32

// WindowStats are a window's numbers, as counts so that a change between
// two windows can be tested for chance. Visitors and Converted are
// HyperLogLog counts (about 2% off), as for every filtered query.
type WindowStats struct {
	Visitors int64 `json:"visitors"`
	// Sessions are those that began in the window; Bounced, those of
	// them with at most one page view.
	Sessions int64 `json:"sessions"`
	Bounced  int64 `json:"bounced"`
	// Converted are the visitors who reached any of the query's goals.
	Converted int64 `json:"converted"`
	// LCP is the 75th percentile of the largest contentful paint in ms,
	// -1 with no samples; LCPSamples, the page loads that measured it.
	LCP        float64 `json:"lcp"`
	LCPSamples int64   `json:"lcp_samples"`
	// PageLoads are the page views that loaded a page, not a single-page
	// app's route change: the first of each load, which carries its wait
	// for the first byte. The proxy's count of pages browsers loaded is
	// set against them, for the visitors the script missed. An older
	// store sends none.
	PageLoads int64 `json:"page_loads,omitempty"`
}

// ComparePath is the store's API for comparing windows: POST with a
// CompareQuery, answering a []WindowStats in the windows' order.
const ComparePath = "/v1/compare"
