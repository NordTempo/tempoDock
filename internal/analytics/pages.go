package analytics

// Pages and events (ADR 0121): each page's visitors, views, time on it,
// bounces and exits, and each custom event's count, with their series
// over the range; and one event's properties by value. Events and
// filtered pages are read from raw events, pages without filters from the
// daily rollups too, for as far back as the store has them.

// MaxPages caps a PagesQuery's pages, MaxEvents an EventsQuery's events
// and MaxEventProps an EventPropsQuery's rows.
const (
	MaxPages      = 200
	MaxEvents     = 200
	MaxEventProps = 200
)

// PagesQuery asks for a site's pages in a range, the most visited first:
// at most Limit, each with its visitors per Bucket ("" for none). Filters
// narrow the page views counted; a page view's next one is read from all
// of its session's page views, so a filter doesn't make every view an
// exit.
type PagesQuery struct {
	Query
	Bucket Bucket `json:"bucket,omitempty"`
	Limit  int    `json:"limit"`
}

// PageStats is one page in a range. Visitors are exact without filters,
// and add up over the range's days: a visitor is another one each UTC day.
// With filters they are estimated (HyperLogLog), as a filtered
// dashboard's are: typically 10% off, and at times more than the views.
type PageStats struct {
	Path     string `json:"path"`
	Visitors int64  `json:"visitors"`
	Views    int64  `json:"views"`
	// Entries are the sessions it began, Bounces those that saw no other
	// page, and Exits the views no other page view followed in their
	// session.
	Entries int64 `json:"entries"`
	Bounces int64 `json:"bounces"`
	Exits   int64 `json:"exits"`
	// TimeOnPage is the mean time from a view to its session's next page
	// view in ms, over the views that had one; 0 when none did.
	TimeOnPage int64 `json:"time_on_page"`
	// LCP is the 75th percentile of its page loads' Largest Contentful
	// Paint in ms; 0 when none measured it, or when a filter is on a
	// dimension Web Vitals don't keep (referrer, channel, UTM).
	LCP    float64      `json:"lcp,omitempty"`
	Series []CountPoint `json:"series,omitempty"`
}

// EventsQuery asks for a site's custom events in a range, the most
// frequent first: at most Limit, each with its count per Bucket ("" for
// none), and only those in Names when it has any (at most MaxEvents). A
// page filter keeps the events sent on that page.
type EventsQuery struct {
	Query
	Bucket Bucket   `json:"bucket,omitempty"`
	Limit  int      `json:"limit"`
	Names  []string `json:"names,omitempty"`
}

// EventStats is one custom event in a range.
type EventStats struct {
	Name     string       `json:"name"`
	Count    int64        `json:"count"`
	Visitors int64        `json:"visitors"`
	Series   []CountPoint `json:"series,omitempty"`
}

// EventPropsQuery asks for one custom event's properties in a range:
// each key's values, the most frequent first, at most Limit rows.
type EventPropsQuery struct {
	Query
	Event string `json:"event"`
	Limit int    `json:"limit"`
}

// EventProp is how often a custom event carried a property's value.
type EventProp struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Count    int64  `json:"count"`
	Visitors int64  `json:"visitors"`
}

// PagesPath, EventsPath and EventPropsPath are the store's APIs for
// Store.Pages, Store.Events and Store.EventProps.
const (
	PagesPath      = "/v1/pages"
	EventsPath     = "/v1/events"
	EventPropsPath = "/v1/event-props"
)
