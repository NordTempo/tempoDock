package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/cmd/dock-analytics/bench"
	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestPages counts three visits: / for a minute then /pricing, / alone,
// and /pricing alone, with /'s paint. A page filter still sees /'s next
// page.
func TestPages(t *testing.T) {
	s := open(t)
	vit := at(1, time.Hour+time.Second, "/")
	vit.Kind, vit.Vitals = analytics.KindVitals, &analytics.Vitals{LCP: 1800, INP: -1, CLS: 0, FCP: 500, TTFB: 100}
	write(t, s, "server-1", 1,
		at(1, time.Hour, "/"), vit, at(1, time.Hour+time.Minute, "/pricing"),
		at(2, 2*time.Hour, "/"),
		at(3, 3*time.Hour, "/pricing"),
	)
	ctx := context.Background()
	got, err := s.Pages(ctx, analytics.PagesQuery{Query: dayQuery, Bucket: analytics.BucketHour})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("pages %+v, want / and /pricing", got)
	}
	home, pricing := got[0], got[1]
	if home.Path != "/" {
		home, pricing = pricing, home
	}
	if home.Views != 2 || home.Entries != 2 || home.Bounces != 1 || home.Exits != 1 || home.TimeOnPage != 60_000 || len(home.Series) != 2 || home.LCP != 1800 {
		t.Errorf("/ = %+v, want 2 views and entries, a bounce, an exit, a minute on it, 2 hours, LCP 1.8 s", home)
	}
	if pricing.Views != 2 || pricing.Entries != 1 || pricing.Bounces != 1 || pricing.Exits != 2 || pricing.TimeOnPage != 0 || pricing.LCP != 0 {
		t.Errorf("/pricing = %+v, want 2 views, an entry, a bounce, 2 exits, no time", pricing)
	}
	// A custom event keeps a session going past a session gap after the
	// range: /late's next page view is still found.
	late := at(4, 23*time.Hour+59*time.Minute, "/late")
	mid := at(4, 24*time.Hour+20*time.Minute, "/late")
	mid.Kind, mid.Name = analytics.KindEvent, "read"
	write(t, s, "server-2", 1, late, mid, at(4, 24*time.Hour+40*time.Minute, "/next"))
	if got, err := s.Pages(ctx, analytics.PagesQuery{Query: dayQuery}); err != nil || len(got) != 3 || got[2].Path != "/late" ||
		got[2].Exits != 0 || got[2].TimeOnPage != 41*60_000 {
		t.Errorf("pages with /late: %+v (%v), want /late with no exit and 41 minutes", got, err)
	}
	if days, err := s.Pages(ctx, analytics.PagesQuery{Query: dayQuery, Bucket: analytics.BucketDay}); err != nil || len(days) != 3 ||
		len(days[0].Series) != 1 || days[0].Series[0].Count != 2 {
		t.Errorf("by day: %+v (%v), want the day's 2 visitors", days, err)
	}
	q := dayQuery
	q.Filters = []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/"}}
	only, err := s.Pages(ctx, analytics.PagesQuery{Query: q})
	if err != nil || len(only) != 1 || only[0].Exits != 1 || only[0].TimeOnPage != 60_000 {
		t.Errorf("filtered by /: %+v (%v), want / with one exit and a minute", only, err)
	}
}

// TestPagesFromRollups reads the same pages from raw page views, from
// rolled-up days between raw edges, and after an older version rebuilt a
// day; then with the rolled-up days' raw page views gone, which only a
// read of the rollups survives.
func TestPagesFromRollups(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	end := day0.AddDate(0, 0, 10)
	if _, err := bench.Seed(ctx, seedWriter{s}, bench.SeedOptions{Events: 30_000, Days: 10, End: end, Seed: 3}); err != nil {
		t.Fatal(err)
	}
	first, last := day0.Add(48*time.Hour), end.Add(-24*time.Hour)
	q := analytics.PagesQuery{Site: bench.MainSite, From: first.Add(-18 * time.Hour).UnixMilli(),
		To: last.Add(19 * time.Hour).UnixMilli(), Bucket: analytics.BucketDay}
	read := func() []analytics.PageStats {
		t.Helper()
		got, err := s.Pages(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	raw := read()
	same := func(when string) {
		t.Helper()
		got := read()
		if len(got) != len(raw) {
			t.Fatalf("%s: %d pages, want %d", when, len(got), len(raw))
		}
		for i, w := range raw {
			// Rolled-up days keep times in units of 100 ms.
			if d := got[i].TimeOnPage - w.TimeOnPage; d >= -pageNextUnit/2 && d <= pageNextUnit/2 {
				got[i].TimeOnPage = w.TimeOnPage
			}
			if !reflect.DeepEqual(got[i], w) {
				t.Fatalf("%s: %+v, want %+v", when, got[i], w)
			}
		}
	}
	rollUp := func() {
		t.Helper()
		if err := s.BuildRollups(ctx); err != nil {
			t.Fatal(err)
		}
	}
	change := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var visitors int64
	for _, x := range raw {
		for _, pt := range x.Series {
			visitors += pt.Count
		}
		visitors -= x.Visitors
		if x.Visitors > x.Views {
			t.Errorf("%s has %d visitors in %d views", x.Path, x.Visitors, x.Views)
		}
	}
	if visitors != 0 {
		t.Errorf("the pages' days have %d visitors more than the pages", visitors)
	}
	rollUp()
	same("rolled up")

	none := analytics.PagesQuery{Site: 77, From: first.UnixMilli(), To: last.UnixMilli()}
	if got, err := s.Pages(ctx, none); err != nil || len(got) != 0 {
		t.Errorf("whole days of a site without visits: %+v (%v), want no pages", got, err)
	}

	change("DELETE FROM rollups WHERE dim = 'page_next' AND day < $1", first.AddDate(0, 0, 3))
	s.filled.Store(false)
	same("not filled yet")
	rollUp()
	same("filled")

	change("DELETE FROM events WHERE ts >= $1 AND ts < $2", first, last)
	same("without the days' raw page views")

	// A day that lost page views before it could be filled is left out,
	// like a pruned one.
	change("DELETE FROM rollups WHERE dim = 'page_next' AND day = $1", first)
	s.filled.Store(false)
	rollUp()
	var day0Views int64
	if err := s.db.QueryRow("SELECT sum(n)::BIGINT FROM rollups WHERE dim = 'page' AND site_id = $1 AND day = $2 AND value = '/'", bench.MainSite, first).Scan(&day0Views); err != nil {
		t.Fatal(err)
	}
	if got := read(); got[0].Path != "/" || got[0].Views != raw[0].Views-day0Views {
		t.Errorf("without a day: %s has %d views, want / with %d", got[0].Path, got[0].Views, raw[0].Views-day0Views)
	}
}

// TestPagesLeaveOutPartDays loses page views of days before they get their
// page_next rows: such a day, and those before it, stay out of the pages
// and of their series, whatever days were rebuilt since.
func TestPagesLeaveOutPartDays(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	change := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Two visits of / then /next on each of six days.
	var events []analytics.Event
	for d := range 6 {
		for v := range 2 {
			off := time.Duration(24*d+1+12*v) * time.Hour
			events = append(events, at(uint64(10*d+v+1), off, "/"), at(uint64(10*d+v+1), off+time.Minute, "/next"))
		}
	}
	write(t, s, "a", 1, events...)
	rollUp := func() {
		t.Helper()
		if err := s.BuildRollups(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rollUp()
	pages := func(when string, days int64) {
		t.Helper()
		got, err := s.Pages(ctx, analytics.PagesQuery{Site: 1, From: day0.UnixMilli(), To: day0.AddDate(0, 0, 6).UnixMilli(), Bucket: analytics.BucketDay})
		if err != nil || len(got) != 2 {
			t.Fatalf("%s: %+v (%v), want / and /next", when, got, err)
		}
		if x := got[0]; x.Path != "/" || x.Views != 2*days || x.Visitors != 2*days || x.TimeOnPage != 60_000 || int64(len(x.Series)) != days {
			t.Errorf("%s: %+v, want %d days with 2 views of a minute", when, x, days)
		}
	}
	pages("rolled up", 6)

	// An older version's rollups, with a day of custom events only.
	signup := at(98, 144*time.Hour, "/")
	signup.Kind, signup.Name = analytics.KindEvent, "signup"
	write(t, s, "custom", 1, signup)
	rollUp()
	change("DELETE FROM rollups WHERE dim = 'page_next'")
	if days, err := s.siteDays(ctx, daysWithoutPageNext); err != nil || len(days) != 6 {
		t.Fatalf("days to fill: %v (%v), want the 6 with page views", days, err)
	}
	s.filled.Store(false)
	rollUp()
	pages("filled", 6)

	// The same, with half of the second day pruned first.
	change("DELETE FROM rollups WHERE dim = 'page_next'")
	change("DELETE FROM events WHERE ts < $1", day0.Add(36*time.Hour))
	s.filled.Store(false)
	rollUp()
	pages("half a day pruned", 4)

	// The first day is rebuilt from a late event, before the part day.
	write(t, s, "late", 1, at(99, time.Hour, "/"))
	rollUp()
	pages("an earlier day rebuilt", 4)

	// Pruned after the days to fill were listed.
	change("DELETE FROM rollups WHERE dim = 'page_next' AND day = $1", day0.AddDate(0, 0, 2))
	change("DELETE FROM events WHERE ts < $1", day0.Add(60*time.Hour))
	if err := s.fillDay(ctx, dimPageNext, []siteDay{{1, day0.AddDate(0, 0, 2)}}); err != nil {
		t.Fatal(err)
	}
	pages("pruned while filling", 3)
}

// TestEvents counts custom events and reads one event's properties,
// keys with dots and quotes too.
func TestEvents(t *testing.T) {
	s := open(t)
	ev := func(v uint64, off time.Duration, name, props string) analytics.Event {
		e := at(v, off, "/")
		e.Kind, e.Name, e.Props = analytics.KindEvent, name, props
		return e
	}
	write(t, s, "server-1", 1,
		ev(1, time.Hour, "signup", `{"plan":"pro","seats":3,"a.b":"x","b\\":"y"}`),
		ev(2, 2*time.Hour, "signup", `{"plan":"free","q\"t":true}`),
		ev(2, 2*time.Hour+time.Second, "click", ``),
	)
	ctx := context.Background()
	got, err := s.Events(ctx, analytics.EventsQuery{Query: dayQuery, Bucket: analytics.BucketHour})
	if err != nil || len(got) != 2 || got[0].Name != "signup" || got[0].Count != 2 || got[0].Visitors != 2 || len(got[0].Series) != 2 {
		t.Fatalf("events %+v (%v), want signup twice over 2 hours, then click", got, err)
	}
	props, err := s.EventProps(ctx, analytics.EventPropsQuery{Query: dayQuery, Event: "signup"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"plan=pro": true, "plan=free": true, "seats=3": true, "a.b=x": true, `q"t=true`: true, `b\=y`: true}
	for _, p := range props {
		delete(want, p.Key+"="+p.Value)
	}
	if len(props) != 6 || len(want) != 0 {
		t.Errorf("props %+v, missing %v", props, want)
	}
	// A page filter keeps the events sent on that page.
	q := dayQuery
	q.Filters = []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/"}}
	if on, err := s.Events(ctx, analytics.EventsQuery{Query: q}); err != nil || len(on) != 2 {
		t.Errorf("events on /: %+v (%v), want both", on, err)
	}
	if named, err := s.Events(ctx, analytics.EventsQuery{Query: dayQuery, Names: []string{"click"}}); err != nil || len(named) != 1 || named[0].Name != "click" {
		t.Errorf("events named click: %+v (%v)", named, err)
	}
	if _, err := s.EventProps(ctx, analytics.EventPropsQuery{Query: dayQuery}); err == nil {
		t.Error("properties of no event were read")
	}
}
