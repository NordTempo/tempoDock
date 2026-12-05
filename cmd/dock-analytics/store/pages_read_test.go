package store

import (
	"context"
	"testing"
	"time"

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
