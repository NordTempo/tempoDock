package analytics

import (
	"strconv"
	"strings"
)

// Sessions and journeys (ADR 0120): a site's visits one by one, newest
// first, each with what it did; and the paths sessions took through the
// site's pages, step by step. Both read raw events, so they see as far
// back as the site's event retention.

// SessionFlag narrows a SessionsQuery to sessions that did something.
type SessionFlag string

const (
	// FlagLong is a session longer than 30 seconds.
	FlagLong SessionFlag = "long"
	// FlagBounced is a session of one page view.
	FlagBounced SessionFlag = "bounced"
	// FlagGoal is a session that reached one of the query's goals.
	FlagGoal SessionFlag = "goal"
	// FlagReplay is a session with a replay.
	FlagReplay SessionFlag = "replay"
	// FlagSlow is a session with a page that waited SlowFirstByte or
	// more for its first byte.
	FlagSlow SessionFlag = "slow"
	// FlagError is a session with a browser error.
	FlagError SessionFlag = "error"
)

// SessionFlags are the flags a SessionsQuery takes.
var SessionFlags = []SessionFlag{FlagLong, FlagBounced, FlagGoal, FlagReplay, FlagSlow, FlagError}

// SlowFirstByte is the wait for a page's first byte, in milliseconds,
// that makes a session slow.
const SlowFirstByte = 1000

// MaxSessions caps a SessionsQuery's sessions.
const MaxSessions = 100

// SessionsQuery asks for a site's sessions that began in the range and
// match the filters (a session matches when any of its events does),
// newest first: at most Limit, after the cursor Before (the page before's
// Next, empty for the newest) to page back, and with every one of Only.
// Goals are what FlagGoal and Session.Goal mean.
type SessionsQuery struct {
	Query
	Only   []SessionFlag `json:"only,omitempty"`
	Goals  []GoalSpec    `json:"goals,omitempty"`
	Limit  int           `json:"limit"`
	Before string        `json:"before,omitempty"`
}

// Session is one visit: when, where from, what it did. ID and Visitor
// are decimal strings: JavaScript can't hold them as numbers.
type Session struct {
	ID      string `json:"id"`
	Visitor string `json:"visitor"`
	// Start and End are its first and last events, Unix ms.
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	// Pages are its page views, Events its custom events, Errors its
	// browser errors.
	Pages  int64 `json:"pages"`
	Events int64 `json:"events"`
	Errors int64 `json:"errors"`
	// Entry and Exit are its first and last pages.
	Entry    string `json:"entry"`
	Exit     string `json:"exit"`
	Channel  string `json:"channel"`
	Referrer string `json:"referrer"`
	Country  string `json:"country"`
	Region   string `json:"region"`
	City     string `json:"city"`
	Browser  string `json:"browser"`
	OS       string `json:"os"`
	Device   string `json:"device"`
	Screen   string `json:"screen"`
	// SlowestByte is its slowest page's wait for the first byte in ms, 0
	// when none was measured.
	SlowestByte uint32 `json:"slowest_byte"`
	Goal        bool   `json:"goal"`
	// Replay is the replay recorded in it, empty for none.
	Replay string `json:"replay,omitempty"`
}

// SessionsResult is a SessionsQuery's answer.
type SessionsResult struct {
	Sessions []Session `json:"sessions"`
	// Next is set when older sessions match too: ask again with Before
	// set to it. It is the last session's start and ID, "ms-id", so
	// sessions that began in the same millisecond page apart.
	Next string `json:"next,omitempty"`
}

// MaxSessionEvents caps the events a SessionQuery answers.
const MaxSessionEvents = 500

// SessionQuery asks for one session's events, oldest first. At is when it
// began (Unix ms), which bounds the scan to the days around it.
type SessionQuery struct {
	Site    int64  `json:"site"`
	Session string `json:"session"`
	At      int64  `json:"at"`
}

// SessionEvent is one event of a session: a page view, a custom event
// with its properties, an outbound click or a browser error.
type SessionEvent struct {
	At    int64  `json:"at"`
	Kind  Kind   `json:"kind"`
	Name  string `json:"name,omitempty"`
	Path  string `json:"path"`
	Props string `json:"props,omitempty"`
	// FirstByte is a page load's wait for its first byte in ms, and
	// Server the server that answered it; 0 when unknown.
	FirstByte uint32 `json:"first_byte,omitempty"`
	Server    int64  `json:"server,omitempty"`
	Release   int64  `json:"release,omitempty"`
}

// JourneysQuery asks for the paths a site's sessions took: their first
// Steps page views (2 to MaxSteps), the most common first, at most
// Limit.
type JourneysQuery struct {
	Query
	Steps int `json:"steps"`
	Limit int `json:"limit"`
}

// MaxSteps and MaxJourneys cap a JourneysQuery.
const (
	MaxSteps    = 5
	MaxJourneys = 200
)

// Journey is a path through a site's pages and the sessions that took
// it; Pages shorter than the steps asked means they left there.
type Journey struct {
	Pages    []string `json:"pages"`
	Sessions int64    `json:"sessions"`
}

// SessionsPath, SessionPath and JourneysPath are the store's APIs for
// these: POST a SessionsQuery for a SessionsResult, a SessionQuery for
// []SessionEvent, a JourneysQuery for []Journey.
const (
	SessionsPath = "/v1/sessions"
	SessionPath  = "/v1/session"
	JourneysPath = "/v1/journeys"
)

// SessionCursor is SessionsResult.Next for a page that ends with a
// session that began at start (the store's order key, Unix ms) with ID id.
func SessionCursor(start int64, id string) string {
	return strconv.FormatInt(start, 10) + "-" + id
}

// ParseSessionCursor splits a SessionsQuery.Before into its start and ID;
// ok is false for one SessionCursor didn't make.
func ParseSessionCursor(c string) (start int64, id string, ok bool) {
	ms, id, found := strings.Cut(c, "-")
	start, err := strconv.ParseInt(ms, 10, 64)
	return start, id, found && err == nil && id != ""
}
