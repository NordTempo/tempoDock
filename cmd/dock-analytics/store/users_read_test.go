package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestUsersAndRetention follows three people over two weeks: a (with the
// high bit set) on days 0, 1 and 7, b first seen three days before the
// range and again on day 1, and c on day 1 only. Each day has its own
// daily visitor ID, as the ingest gives them.
func TestUsersAndRetention(t *testing.T) {
	s := open(t)
	const a, b, c = 1<<63 | 0xa, 0xb, 0xc
	day := 24 * time.Hour
	seen := func(person uint64, d time.Duration, path string) analytics.Event {
		e := at(person^uint64(d/day+100), d+time.Hour, path)
		e.Person = person
		return e
	}
	early := seen(b, -3*day, "/")
	early.Channel = "search"
	write(t, s, "server-1", 1,
		early,
		seen(a, 0, "/"), seen(a, 0, "/pricing"),
		seen(a, day, "/"), seen(b, day, "/"), seen(c, day, "/"),
		seen(a, 7*day, "/"),
	)
	ctx := context.Background()
	q := analytics.Query{Site: 1, From: day0.UnixMilli(), To: day0.Add(14 * day).UnixMilli()}

	users, err := s.Users(ctx, analytics.UsersQuery{Query: q})
	if err != nil || len(users) != 3 {
		t.Fatalf("users %+v (%v), want a, b and c", users, err)
	}
	if u := users[0]; u.ID != "800000000000000a" || u.Sessions != 3 || u.Pageviews != 4 || u.FirstSeen != day0.Add(time.Hour).UnixMilli() {
		t.Errorf("first user %+v, want a with 3 sessions and 4 page views, first seen on day 0", u)
	}
	// b came from search before the range and directly in it: first seen
	// and its channel are the search visit's, filtered or not.
	home := q
	home.Filters = []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/"}}
	for _, query := range []analytics.Query{q, home} {
		got, err := s.Users(ctx, analytics.UsersQuery{Query: query})
		i := slices.IndexFunc(got, func(u analytics.User) bool { return u.ID == "000000000000000b" })
		if err != nil || i < 0 || got[i].FirstSeen != day0.Add(-3*day+time.Hour).UnixMilli() || got[i].Channel != "search" {
			t.Errorf("users %+v (%v) with %v, want b first seen 3 days before the range, from search", got, err, query.Filters)
		}
	}
	if daily, err := s.Users(ctx, analytics.UsersQuery{Query: q, Daily: true}); err != nil || len(daily) != 5 {
		t.Errorf("daily users %+v (%v), want 5 daily visitors", daily, err)
	}

	days, err := s.User(ctx, analytics.UserQuery{Site: 1, ID: users[0].ID, From: q.From, To: q.To})
	if want := []int64{day0.UnixMilli(), day0.Add(day).UnixMilli(), day0.Add(7 * day).UnixMilli()}; err != nil || !slices.Equal(days, want) {
		t.Errorf("a's days %v (%v), want %v", days, err, want)
	}
	if _, err := s.User(ctx, analytics.UserQuery{Site: 1, ID: "nope", From: q.From, To: q.To}); err == nil {
		t.Error("a bad ID was read")
	}

	byDay, err := s.Retention(ctx, analytics.RetentionQuery{Query: q, Bucket: analytics.BucketDay})
	if err != nil || len(byDay) != 2 || byDay[0].Size != 1 || !slices.Equal(byDay[0].Active, []int64{1, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}) ||
		byDay[1].Start != day0.Add(day).UnixMilli() || len(byDay[1].Active) != 13 || byDay[1].Active[0] != 1 {
		t.Errorf("by day %+v (%v), want a's cohort back on days 1 and 7, then c's; b is in none", byDay, err)
	}
	byWeek, err := s.Retention(ctx, analytics.RetentionQuery{Query: q, Bucket: analytics.BucketWeek})
	if err != nil || len(byWeek) != 1 || byWeek[0].Start != day0.UnixMilli() || !slices.Equal(byWeek[0].Active, []int64{2, 1}) {
		t.Errorf("by week %+v (%v), want a and c, a back in week 2", byWeek, err)
	}
	// A page filter keeps a session whose entry it leaves out, the first
	// visit, and every cohort's size.
	pricing := q
	pricing.Filters = []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/pricing"}}
	if f, err := s.Users(ctx, analytics.UsersQuery{Query: pricing}); err != nil || len(f) != 1 || f[0].Sessions != 1 ||
		f[0].FirstSeen != day0.Add(time.Hour).UnixMilli() {
		t.Errorf("users on /pricing %+v (%v), want a with one session", f, err)
	}
	if f, err := s.Retention(ctx, analytics.RetentionQuery{Query: pricing, Bucket: analytics.BucketDay}); err != nil || len(f) != 2 ||
		f[1].Size != 1 || f[1].Active[0] != 0 {
		t.Errorf("retention on /pricing %+v (%v), want c's cohort of 1, not active on /pricing", f, err)
	}
	// Sixteen days from noon touch 17 UTC days.
	noon := analytics.Query{Site: 1, From: day0.Add(12 * time.Hour).UnixMilli(), To: day0.Add(16*day + 12*time.Hour).UnixMilli()}
	if _, err := s.Retention(ctx, analytics.RetentionQuery{Query: noon, Bucket: analytics.BucketDay}); err == nil {
		t.Error("17 days of cohorts were read")
	}
	q.To = day0.Add(30 * day).UnixMilli()
	if _, err := s.Retention(ctx, analytics.RetentionQuery{Query: q, Bucket: analytics.BucketDay}); err == nil {
		t.Error("30 day cohorts were read")
	}
}
