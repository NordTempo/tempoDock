package store

import (
	"context"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestSessionList lists three sessions newest first: one bounced, one
// reaching the goal over a minute with a slow page and an error, one
// from the day before (left out). Flags, filters and paging narrow it,
// and a session's events come back in order.
func TestSessionList(t *testing.T) {
	s := open(t)
	slow := at(2, 2*time.Hour, "/")
	slow.FirstByte = 1500
	buy := at(2, 2*time.Hour+40*time.Second, "/checkout")
	buy.Kind, buy.Name, buy.Path = analytics.KindEvent, "purchase", "/checkout"
	yesterday := at(9, -3*time.Hour, "/")
	write(t, s, "server-1", 1,
		yesterday,
		at(1, time.Hour, "/blog"),
		slow, at(2, 2*time.Hour+30*time.Second, "/checkout"), buy, at(2, 2*time.Hour+70*time.Second, "/thanks"),
		boom(2, 2*time.Hour+50*time.Second, 7, "x is undefined"),
		at(3, 3*time.Hour, "/"), at(3, 3*time.Hour+10*time.Second, "/pricing"),
	)
	ctx := context.Background()
	goal := []analytics.GoalSpec{{Kind: analytics.GoalEvent, Match: "purchase"}}
	got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Goals: goal})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sessions) != 3 || got.More {
		t.Fatalf("sessions %+v, want 3 and no more", got)
	}
	v3, v2, v1 := got.Sessions[0], got.Sessions[1], got.Sessions[2]
	if v3.Entry != "/" || v3.Exit != "/pricing" || v3.Pages != 2 || v3.Goal {
		t.Errorf("newest %+v, want / to /pricing, 2 pages, no goal", v3)
	}
	if v2.Pages != 3 || v2.Events != 1 || v2.Errors != 1 || !v2.Goal || v2.SlowestByte != 1500 || v2.End-v2.Start != 70_000 || v2.Exit != "/thanks" {
		t.Errorf("second %+v, want 3 pages, an event, an error, the goal, a slow page, 70 s", v2)
	}
	if v1.Pages != 1 || v1.Entry != "/blog" || v1.Exit != "/blog" {
		t.Errorf("oldest %+v, want one page of /blog", v1)
	}
	for _, c := range []struct {
		only []analytics.SessionFlag
		want int
	}{
		{[]analytics.SessionFlag{analytics.FlagBounced}, 1},
		{[]analytics.SessionFlag{analytics.FlagLong}, 1},
		{[]analytics.SessionFlag{analytics.FlagGoal, analytics.FlagSlow, analytics.FlagError}, 1},
		{[]analytics.SessionFlag{analytics.FlagReplay}, 0},
	} {
		got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Goals: goal, Only: c.only})
		if err != nil || len(got.Sessions) != c.want {
			t.Errorf("only %v: %d sessions (%v), want %d", c.only, len(got.Sessions), err, c.want)
		}
	}
	// A session matches when any event does: all its pages still count.
	q := dayQuery
	q.Filters = []analytics.Filter{{Dimension: analytics.DimPage, Op: analytics.OpIs, Value: "/thanks"}}
	if got, err := s.Sessions(ctx, analytics.SessionsQuery{Query: q}); err != nil || len(got.Sessions) != 1 || got.Sessions[0].Pages != 3 {
		t.Errorf("filtered by /thanks: %+v (%v), want the 3-page session", got, err)
	}
	page, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Limit: 2})
	if err != nil || len(page.Sessions) != 2 || !page.More {
		t.Fatalf("first page %+v (%v), want 2 and more", page, err)
	}
	rest, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Limit: 2, Before: page.Sessions[1].Start})
	if err != nil || len(rest.Sessions) != 1 || rest.More || rest.Sessions[0].Entry != "/blog" {
		t.Errorf("next page %+v (%v), want the /blog session", rest, err)
	}
	if _, err := s.Sessions(ctx, analytics.SessionsQuery{Query: dayQuery, Only: []analytics.SessionFlag{"tall"}}); err == nil {
		t.Error("an unknown flag was taken")
	}

	events, err := s.Session(ctx, analytics.SessionQuery{Site: 1, Session: v2.ID, At: v2.Start})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []analytics.Kind
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	want := []analytics.Kind{analytics.KindPageview, analytics.KindPageview, analytics.KindEvent, analytics.KindError, analytics.KindPageview}
	if len(events) != len(want) || events[0].FirstByte != 1500 || events[2].Name != "purchase" || events[3].Name != "TypeError" {
		t.Fatalf("events %+v, want page, page, purchase, error, page", events)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Errorf("event %d is kind %d, want %d", i, kinds[i], want[i])
		}
	}
}

// TestJourneys counts the paths of the sessions' first pages: two took
// / then /pricing, one / alone, one /blog then / then /pricing.
func TestJourneys(t *testing.T) {
	s := open(t)
	write(t, s, "server-1", 1,
		at(1, time.Hour, "/"), at(1, time.Hour+time.Minute, "/pricing"),
		at(2, 2*time.Hour, "/"), at(2, 2*time.Hour+time.Minute, "/pricing"), at(2, 2*time.Hour+2*time.Minute, "/docs"),
		at(3, 3*time.Hour, "/"),
		at(4, 4*time.Hour, "/blog"), at(4, 4*time.Hour+time.Minute, "/"), at(4, 4*time.Hour+2*time.Minute, "/pricing"),
	)
	got, err := s.Journeys(context.Background(), analytics.JourneysQuery{Query: dayQuery, Steps: 2})
	if err != nil {
		t.Fatal(err)
	}
	want := []analytics.Journey{{Pages: []string{"/", "/pricing"}, Sessions: 2}, {Pages: []string{"/"}, Sessions: 1}, {Pages: []string{"/blog", "/"}, Sessions: 1}}
	if len(got) != len(want) {
		t.Fatalf("journeys %+v, want %+v", got, want)
	}
	for i := range want {
		if fmtPages(got[i]) != fmtPages(want[i]) {
			t.Errorf("journey %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if _, err := s.Journeys(context.Background(), analytics.JourneysQuery{Query: dayQuery, Steps: 9}); err == nil {
		t.Error("9 steps were taken")
	}
}

func fmtPages(j analytics.Journey) string {
	out := ""
	for _, p := range j.Pages {
		out += p + " > "
	}
	return out + string(rune('0'+j.Sessions))
}
