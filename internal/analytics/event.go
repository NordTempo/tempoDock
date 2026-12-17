// Package analytics is Dock Analytics' shared vocabulary (ADR 0037): the
// events the ingest records, the store's interface and its HTTP client.
//
// Events flow one way: a browser on a site sends them to the ingest of the
// server that hosts the site, which appends them to its spool; the control
// plane forwards spooled events to the store, which runs as the
// dock-analytics container on the analytics server. Dashboards ask the
// store through the control plane.
//
// This package is pure Go and small: the dock binary links it, the
// dock-analytics program (its own module, CGO and DuckDB) imports it for
// the wire types.
package analytics

// Kind is what an event records.
type Kind uint8

const (
	// KindPageview is a page load or a single-page app's route change.
	KindPageview Kind = 1
	// KindEvent is a custom event: dock.track(name, props).
	KindEvent Kind = 2
	// KindOutbound is a click on a link to another site.
	KindOutbound Kind = 3
	// KindError is an uncaught error or an unhandled promise rejection
	// (phase A2); Name is its message and Error the rest.
	KindError Kind = 4
	// KindVitals is a page load's Web Vitals (phase A2), sent once as the
	// page is hidden; Vitals holds them.
	KindVitals Kind = 5
	// KindBot is a page load left out of visits as a bot's (ADR 0116):
	// Name is the bot's ID when Dock knows it (internal/analytics/bots)
	// and Reason why it was left out. The store only counts these, per
	// site, day, bot and reason.
	KindBot Kind = 6
)

// BotReason is why a hit was left out as a bot's. Stored with the counts:
// values never change meaning.
type BotReason uint8

const (
	// BotUserAgent: the user agent is a bot's.
	BotUserAgent BotReason = 1
	// BotAutomation: the browser says it is driven by automation
	// (navigator.webdriver, a driver's globals).
	BotAutomation BotReason = 2
	// BotHeaders: the request lacks headers every browser sends.
	BotHeaders BotReason = 3
	// BotSigns: weaker signs added up (a headless window, a test
	// screen size, a years-old browser).
	BotSigns BotReason = 4
	// BotNetwork: it came from a network that only runs crawlers and
	// scanners. The store decides this one, from the address's network.
	BotNetwork BotReason = 5
	// BotHosting: it came from a hosting provider's network and showed
	// signs of automation too (store).
	BotHosting BotReason = 6
	// BotRate: its address loaded pages faster than a person can, over
	// 120 a minute.
	BotRate BotReason = 7
	// BotNoPage: its address loaded no page on the hostname from Dock's
	// proxy before it: the beacon was posted without one.
	BotNoPage BotReason = 8
	// BotIdle: the page load showed a sign of automation, and its page
	// was hidden before anyone pressed, typed, touched or moved the
	// pointer, or it had been visible 5 s.
	BotIdle BotReason = 9
)

// Event is one thing a visitor did on a site, as the ingest records it and
// the store keeps it. JSON names are short: events are spooled and sent as
// JSON lines, and every byte is paid for per event.
//
// The ingest fills everything but the location and the session; the store
// looks the location up from IPPrefix (then drops it) and assigns the
// session.
type Event struct {
	// Time is when the ingest received the event, in Unix milliseconds.
	Time int64 `json:"t"`
	// Site, Service and Release are IDs from Dock's database: the site the
	// hostname belongs to, and the service and release that served it at
	// that moment.
	Site     int64  `json:"s"`
	Service  int64  `json:"sv"`
	Release  int64  `json:"rl"`
	Hostname string `json:"h"`
	Kind     Kind   `json:"k"`
	// Name is a custom event's name; for outbound clicks the link's URL.
	Name string `json:"n,omitempty"`
	// Path is the page's path, without the query.
	Path string `json:"p"`
	// Referrer is the referring site's hostname; empty for direct visits
	// and for navigation within the site.
	Referrer string `json:"r,omitempty"`
	// Channel is where the visit came from (direct, search, social, ...),
	// derived from the referrer and UTM parameters.
	Channel     string `json:"ch,omitempty"`
	UTMSource   string `json:"us,omitempty"`
	UTMMedium   string `json:"um,omitempty"`
	UTMCampaign string `json:"uc,omitempty"`
	UTMTerm     string `json:"ut,omitempty"`
	UTMContent  string `json:"ux,omitempty"`
	// Visitor is hash(daily salt, site, IP, user agent): the same person
	// on the same day, and nothing that names them (ADR 0037, cookieless).
	Visitor uint64 `json:"v"`
	// Person is hash(yearly salt, site, IP, user agent) for a site that
	// remembers visitors (ADR 0122): the same person across the days of a
	// UTC year. 0 for every other site; counts keep using Visitor.
	Person uint64 `json:"pn,omitempty"`
	// IPPrefix is the client's address cut to /24 (IPv6 /48), for the
	// location lookup only. The store never keeps it.
	IPPrefix       string `json:"ip,omitempty"`
	Browser        string `json:"b,omitempty"`
	BrowserVersion string `json:"bv,omitempty"`
	OS             string `json:"o,omitempty"`
	OSVersion      string `json:"ov,omitempty"`
	// Device is desktop, mobile or tablet.
	Device   string `json:"d,omitempty"`
	ScreenW  uint16 `json:"sw,omitempty"`
	ScreenH  uint16 `json:"sh,omitempty"`
	Language string `json:"l,omitempty"`
	// Country, Region and City are where the event came from, which the
	// store looks up from IPPrefix; the ingest never sets them.
	Country string `json:"cc,omitempty"`
	Region  string `json:"rg,omitempty"`
	City    string `json:"ci,omitempty"`
	// Lat and Lon are the city's coordinates, which the store keeps once
	// per city for the Globe's map (ADR 0117); 0 when unknown.
	Lat float64 `json:"la,omitempty"`
	Lon float64 `json:"lo,omitempty"`
	// FirstByte is how long a page load waited for the first byte of the
	// page, in milliseconds, as the browser measured it (navigation
	// timing's responseStart): sent with a page load's first page view
	// only, 0 otherwise. The map's Servers layer shows it (ADR 0118).
	FirstByte uint32 `json:"fb,omitempty"`
	// Server is the Dock server whose spool the event came through, the
	// one that answered the visitor. The store fills it from the
	// forwarder's source (SourceServer); 0 when unknown.
	Server int64 `json:"sr,omitempty"`
	// Props are a custom event's properties: a JSON object of string,
	// number and boolean values, at most MaxProps of them.
	Props string `json:"pr,omitempty"`
	// Error is a KindError's type, stack and group; nil otherwise.
	Error *ErrorInfo `json:"er,omitempty"`
	// Vitals are a KindVitals' measurements; nil otherwise.
	Vitals *Vitals `json:"vt,omitempty"`
	// Reason is why a KindBot was left out.
	Reason BotReason `json:"br,omitempty"`
	// Signs is how automated a kept event looked, too little to leave it
	// out alone: the store leaves out events from a hosting network with
	// HostingSigns or more.
	Signs uint8 `json:"bs,omitempty"`
	// Idle is set when the page load's visitor neither interacted nor
	// kept the page visible 5 s: the store leaves out idle events from a
	// hosting network.
	Idle bool `json:"id,omitempty"`
}

// HostingSigns is the Signs that, from a hosting provider's network, make
// an event a bot's (BotHosting).
const HostingSigns = 2

// ErrorInfo is what an error event carries besides its message.
type ErrorInfo struct {
	// Type is the error's constructor ("TypeError"), or "rejection" for
	// a rejected promise whose reason isn't an Error.
	Type string `json:"ty,omitempty"`
	// Stack is the stack trace as the browser wrote it, capped.
	Stack string `json:"st,omitempty"`
	// Frame is the top frame: the function and the script's path,
	// without its line and column or a bundler's content hash.
	Frame string `json:"fr,omitempty"`
	// Group is the error's fingerprint: errors of the same type, message
	// (with numbers made alike) and top frame share it.
	Group uint64 `json:"g"`
}

// Vitals are one page load's Web Vitals. A value the browser didn't
// measure (no interaction for INP, an unsupported browser) is -1.
// Times are milliseconds; CLS is the layout shift score.
type Vitals struct {
	LCP  float64 `json:"lcp"`
	INP  float64 `json:"inp"`
	CLS  float64 `json:"cls"`
	FCP  float64 `json:"fcp"`
	TTFB float64 `json:"ttfb"`
}

// MaxProps caps a custom event's properties.
const MaxProps = 30
