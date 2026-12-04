package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestServers writes page views through two servers' spools, from Oslo
// and Bergen, and reads which server answered each city and how fast:
// the median of the waits measured, by the source the events came
// through, not by what a writer claims.
func TestServers(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	locate := func(prefix string) Location {
		if prefix == "198.51.100.0" {
			return Location{Country: "NO", Region: "Vestland", City: "Bergen", Lat: 60.39, Lon: 5.32}
		}
		return Location{Country: "NO", Region: "Oslo", City: "Oslo", Lat: 59.91, Lon: 10.75}
	}
	view := func(visitor uint64, prefix string, firstByte uint32) analytics.Event {
		e := at(visitor, time.Duration(visitor)*time.Minute, "/")
		e.IPPrefix, e.FirstByte, e.Server = prefix, firstByte, 99
		return e
	}
	if _, _, err := s.Write(ctx, analytics.ServerSource(7), 1, []analytics.Event{
		view(1, "192.0.2.0", 40), view(2, "192.0.2.0", 60), view(3, "192.0.2.0", 0),
		view(4, "198.51.100.0", 300),
	}, locate); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Write(ctx, analytics.ServerSource(9), 1, []analytics.Event{view(5, "192.0.2.0", 20)}, locate); err != nil {
		t.Fatal(err)
	}
	// A seed's events keep their own server; another source's claim is
	// ignored (a write without a server's spool counts for none).
	if _, _, err := s.Write(ctx, analytics.SeedSource, 1, []analytics.Event{view(6, "198.51.100.0", 500)}, locate); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Write(ctx, "elsewhere", 1, []analytics.Event{view(7, "198.51.100.0", 900)}, locate); err != nil {
		t.Fatal(err)
	}
	got, err := s.Servers(ctx, analytics.ServersQuery{Query: dayQuery})
	if err != nil {
		t.Fatal(err)
	}
	oslo := analytics.Place{Country: "NO", Region: "Oslo", City: "Oslo", Lat: 59.91, Lon: 10.75}
	bergen := analytics.Place{Country: "NO", Region: "Vestland", City: "Bergen", Lat: 60.39, Lon: 5.32}
	route := func(p analytics.Place, visitors int64, server int64, ms uint32) analytics.Route {
		p.Visitors = visitors
		return analytics.Route{Place: p, Server: server, FirstByte: ms}
	}
	if len(got.Routes) != 4 {
		t.Fatalf("routes %+v, want 4", got.Routes)
	}
	if got.Routes[0] != route(oslo, 3, 7, 50) {
		t.Errorf("busiest route %+v, want Oslo on 7: 3 visitors, 50 ms (of 40 and 60)", got.Routes[0])
	}
	for _, want := range []analytics.Route{route(bergen, 1, 7, 300), route(oslo, 1, 9, 20), route(bergen, 1, 99, 500)} {
		if !slices.Contains(got.Routes, want) {
			t.Errorf("routes %+v lack %+v", got.Routes, want)
		}
	}
	slices.SortFunc(got.Servers, func(a, b analytics.ServerLoad) int { return int(a.Server - b.Server) })
	if len(got.Servers) != 3 || got.Servers[0] != (analytics.ServerLoad{Server: 7, Visitors: 4, FirstByte: 60}) ||
		got.Servers[1] != (analytics.ServerLoad{Server: 9, Visitors: 1, FirstByte: 20}) ||
		got.Servers[2] != (analytics.ServerLoad{Server: 99, Visitors: 1, FirstByte: 500}) {
		t.Errorf("servers %+v, want 7 with 4 visitors at 60 ms, 9 with 1 at 20 ms, 99 with 1 at 500 ms", got.Servers)
	}
}
