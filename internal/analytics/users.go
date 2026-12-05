package analytics

// Users and retention (ADR 0122): the people a site that remembers
// visitors saw in a range, and how many of each period's new people came
// back in the periods after. A person is an event's Person, a yearly hash;
// a site that doesn't remember has its daily Visitor instead, so its
// people last a day.

// MaxUsers caps a UsersQuery's people, MaxActiveDays a UserQuery's days
// and MaxCohorts a RetentionQuery's periods.
const (
	MaxUsers      = 200
	MaxActiveDays = 90
	MaxCohorts    = 16
)

// UsersQuery asks for the people seen in a range, the most sessions
// first, at most Limit. Daily counts daily visitors instead of people,
// for a site that doesn't remember them.
type UsersQuery struct {
	Query
	Daily bool `json:"daily,omitempty"`
	Limit int  `json:"limit"`
}

// User is one person in a range: the sessions that began in it and their
// page views in it,
// when they were first seen (in the store's raw events, so up to the
// event retention before the range) and last seen, and where and on what
// they were last.
type User struct {
	// ID is the person's (or daily visitor's) hash as 16 hex digits.
	ID        string `json:"id"`
	FirstSeen int64  `json:"first_seen"`
	LastSeen  int64  `json:"last_seen"`
	Sessions  int64  `json:"sessions"`
	Pageviews int64  `json:"pageviews"`
	// Channel is how they first came in the range.
	Channel string `json:"channel"`
	Country string `json:"country"`
	City    string `json:"city"`
	Browser string `json:"browser"`
	OS      string `json:"os"`
	Device  string `json:"device"`
}

// UserQuery asks for the UTC days in a range (at most MaxActiveDays) on
// which a person was seen.
type UserQuery struct {
	Site  int64  `json:"site"`
	ID    string `json:"id"`
	Daily bool   `json:"daily,omitempty"`
	From  int64  `json:"from"`
	To    int64  `json:"to"`
}

// RetentionQuery asks for cohorts by Bucket (day or week) in a range of
// at most MaxCohorts of them: the people first seen in each period, and
// how many of them were seen in it and each later period of the range.
// People first seen before the range belong to no cohort.
type RetentionQuery struct {
	Query
	Bucket Bucket `json:"bucket"`
}

// PeriodStart is the start (Unix ms) of the retention period of bucket b
// (day or week) that t falls in. Weeks start on Monday, as the store's
// time_bucket aligns them: 1 January 1970 was a Thursday.
func PeriodStart(t int64, b Bucket) int64 {
	const day = 86_400_000
	if b == BucketWeek {
		return t - ((t+3*day)%(7*day)+7*day)%(7*day)
	}
	return t - (t%day+day)%day
}

// Cohort is the people first seen in the period starting at Start, and
// how many of them were seen in that period and each one after up to the
// range's end, in order: Active[0] is Size.
type Cohort struct {
	Start  int64   `json:"start"`
	Size   int64   `json:"size"`
	Active []int64 `json:"active"`
}

// UsersPath, UserPath and RetentionPath are the store's APIs for
// Store.Users, Store.User and Store.Retention.
const (
	UsersPath     = "/v1/users"
	UserPath      = "/v1/user"
	RetentionPath = "/v1/retention"
)
