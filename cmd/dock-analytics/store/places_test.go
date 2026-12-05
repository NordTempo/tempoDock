package store

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// TestPlaces writes page views from three cities, one of them located
// before the store kept coordinates, and one whose writer sent its own
// (which the store never keeps), and reads the range's places from
// the raw events and again once the day is rolled up.
func TestPlaces(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	locate := func(prefix string) Location {
		switch prefix {
		case "192.0.2.0":
			return Location{Country: "NO", Region: "Oslo", City: "Oslo", Lat: 59.91, Lon: 10.75}
		case "198.51.100.0":
			return Location{Country: "NO", Region: "Vestland", City: "Bergen", Lat: 60.39, Lon: 5.32}
		}
		return Location{Country: "SE", Region: "Stockholm", City: "Stockholm"} // no coordinates
	}
	from := func(e analytics.Event, prefix string) analytics.Event {
		e.IPPrefix = prefix
		return e
	}
	batch := []analytics.Event{
		from(at(1, time.Hour, "/"), "192.0.2.0"),
		from(at(2, time.Hour, "/"), "192.0.2.0"),
		from(at(3, 2*time.Hour, "/"), "198.51.100.0"),
		from(at(4, 2*time.Hour, "/"), "203.0.113.0"),
	}
	sent := at(5, 2*time.Hour, "/")
	sent.Country, sent.Region, sent.City, sent.Lat, sent.Lon = "DK", "Hovedstaden", "Copenhagen", 1, 1
	batch = append(batch, sent)
	if _, _, err := s.Write(ctx, "server-1", 1, batch, locate); err != nil {
		t.Fatal(err)
	}
	// Oslo again in a later batch: written once.
	if _, _, err := s.Write(ctx, "server-1", 2, []analytics.Event{from(at(1, 3*time.Hour, "/a"), "192.0.2.0")}, locate); err != nil {
		t.Fatal(err)
	}
	want := []analytics.Place{
		{Country: "NO", Region: "Oslo", City: "Oslo", Lat: 59.91, Lon: 10.75, Visitors: 2},
		{Country: "NO", Region: "Vestland", City: "Bergen", Lat: 60.39, Lon: 5.32, Visitors: 1},
	}
	check := func(when string) {
		t.Helper()
		got, err := s.Places(ctx, analytics.PlacesQuery{Query: dayQuery})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: places %+v, want %+v", when, got, want)
		}
	}
	check("raw")
	s.now = func() time.Time { return day0.Add(48 * time.Hour) }
	if err := s.BuildRollups(ctx); err != nil {
		t.Fatal(err)
	}
	check("rolled up")
	// A day rolled up before rollups had cities gets them on the next
	// start, from its events.
	if _, err := s.db.Exec("DELETE FROM rollups WHERE dim = 'place'"); err != nil {
		t.Fatal(err)
	}
	s.placesFilled.Store(false)
	if err := s.BuildRollups(ctx); err != nil {
		t.Fatal(err)
	}
	check("rolled up before cities")
	if err := s.BuildRollups(ctx); err != nil {
		t.Fatal(err)
	}
	check("filled once")
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM places").Scan(&n); err != nil || n != 2 {
		t.Errorf("%d places kept (%v), want Oslo and Bergen once each", n, err)
	}

	// Stockholm, located before the store kept coordinates, gets them
	// from the location database by its name; Copenhagen, which it can't
	// place, is asked for again only on the next FindCities.
	var asked map[City]bool
	s.FindCities(func(_ context.Context, want map[City]bool) (map[City][2]float64, error) {
		asked = want
		return map[City][2]float64{{"SE", "Stockholm", "Stockholm"}: {59.33, 18.07}}, nil
	})
	if err := s.BuildRollups(ctx); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(asked, map[City]bool{{"SE", "Stockholm", "Stockholm"}: true, {"DK", "Hovedstaden", "Copenhagen"}: true}) {
		t.Errorf("asked for %v, want Stockholm and Copenhagen", asked)
	}
	want = append(want, analytics.Place{Country: "SE", Region: "Stockholm", City: "Stockholm", Lat: 59.33, Lon: 18.07, Visitors: 1})
	check("placed by name")
	asked = nil
	if err := s.BuildRollups(ctx); err != nil || asked != nil {
		t.Errorf("a second pass asked for %v (%v), want nothing", asked, err)
	}
	// A new location database (another FindCities) asks for the rest.
	s.FindCities(func(_ context.Context, want map[City]bool) (map[City][2]float64, error) {
		asked = want
		return nil, nil
	})
	if err := s.BuildRollups(ctx); err != nil || !maps.Equal(asked, map[City]bool{{"DK", "Hovedstaden", "Copenhagen"}: true}) {
		t.Errorf("a new database asked for %v (%v), want Copenhagen", asked, err)
	}
}
