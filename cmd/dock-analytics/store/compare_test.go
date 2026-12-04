package store

import (
	"context"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestCompare counts three windows in one call: two hours with three
// sessions (two of them bounced, one reaching the goal, two loading a
// page), the two hours after with one engaged session, and an empty hour
// later on.
func TestCompare(t *testing.T) {
	s := open(t)
	vital := func(visitor uint64, offset time.Duration, lcp float64) analytics.Event {
		e := at(visitor, offset, "/")
		e.Kind, e.Vitals = analytics.KindVitals, &analytics.Vitals{LCP: lcp, INP: -1, CLS: 0, FCP: 500, TTFB: 100}
		return e
	}
	// Page loads carry their wait for the first byte; the rest are
	// route changes.
	load := func(visitor uint64, offset time.Duration) analytics.Event {
		e := at(visitor, offset, "/")
		e.FirstByte = 80
		return e
	}
	copyEvent := at(3, 61*time.Minute, "/")
	copyEvent.Kind, copyEvent.Name = analytics.KindEvent, "copy"
	write(t, s, "server-1", 1,
		load(1, 10*time.Minute), at(1, 12*time.Minute, "/signup"), vital(1, 10*time.Minute, 1000),
		load(2, 20*time.Minute), vital(2, 20*time.Minute, 2000),
		at(3, 60*time.Minute, "/"), copyEvent,
		at(4, 150*time.Minute, "/"), at(4, 151*time.Minute, "/docs"), vital(4, 150*time.Minute, 3000),
	)
	hour := func(h int) int64 { return day0.Add(time.Duration(h) * time.Hour).UnixMilli() }
	got, err := s.Compare(context.Background(), analytics.CompareQuery{
		Site:    1,
		Windows: []analytics.Window{{From: hour(0), To: hour(2)}, {From: hour(2), To: hour(4)}, {From: hour(10), To: hour(11)}},
		Goals:   []analytics.GoalSpec{{Kind: analytics.GoalPage, Match: "/signup"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d windows, want 3", len(got))
	}
	if a := got[0]; a.Visitors != 3 || a.Sessions != 3 || a.Bounced != 2 || a.Converted != 1 || a.PageLoads != 2 || a.LCPSamples != 2 || a.LCP < 1000 || a.LCP > 2000 {
		t.Errorf("first window %+v, want 3 visitors, 3 sessions, 2 bounced, 1 converted, 2 page loads, LCP p75 of 1000 and 2000 (a sample's)", a)
	}
	if b := got[1]; b != (analytics.WindowStats{Visitors: 1, Sessions: 1, LCP: 3000, LCPSamples: 1}) {
		t.Errorf("second window %+v, want 1 engaged visitor, LCP 3000", b)
	}
	if c := got[2]; c != (analytics.WindowStats{LCP: -1}) {
		t.Errorf("empty window %+v, want nothing and no LCP", c)
	}
	if _, err := s.Compare(context.Background(), analytics.CompareQuery{Site: 1, Windows: []analytics.Window{{From: hour(2), To: hour(2)}}}); err == nil {
		t.Error("an empty window was compared")
	}
}
