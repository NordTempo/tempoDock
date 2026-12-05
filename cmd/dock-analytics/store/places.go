package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Places (ADR 0117): the store keeps each city's coordinates once, when
// it first locates a visitor there, so the Globe can put a site's cities
// on its map. Events keep only the names; Places breaks a range down by
// city, rolled up like any dimension, and adds the coordinates.

// placesSchema holds a row per city ever located, a few thousand in a
// busy store. Never pruned: a city's coordinates don't change.
const placesSchema = `
CREATE TABLE IF NOT EXISTS places (
    country VARCHAR NOT NULL,
    region  VARCHAR NOT NULL,
    city    VARCHAR NOT NULL,
    lat     DOUBLE NOT NULL,
    lon     DOUBLE NOT NULL,
    PRIMARY KEY (country, region, city)
);
`

// dimPlace breaks events down by city as "country|region|city": the
// store's own dimension for Places, rolled up with the others but not one
// dashboards show.
const dimPlace analytics.Dimension = "place"

// placeExpr is dimPlace's value, in SQL.
const placeExpr = "(country || '|' || region || '|' || city)"

// maxKnownPlaces bounds the cities the store remembers having written;
// past it, it starts over, and a city written again is only rewritten.
const maxKnownPlaces = 20_000

type placeKey struct{ country, region, city string }

// newPlaces returns the batch's located cities the store hasn't written
// since it started, with their coordinates.
func (s *Store) newPlaces(events []analytics.Event) map[placeKey][2]float64 {
	var out map[placeKey][2]float64
	for i := range events {
		e := &events[i]
		if e.City == "" || e.Lat == 0 && e.Lon == 0 {
			continue
		}
		k := placeKey{e.Country, e.Region, e.City}
		if _, ok := s.places[k]; ok {
			continue
		}
		if out == nil {
			out = map[placeKey][2]float64{}
		}
		out[k] = [2]float64{e.Lat, e.Lon}
	}
	return out
}

// writePlaces writes new cities in the open transaction.
func writePlaces(ctx context.Context, ex driver.ExecerContext, places map[placeKey][2]float64) error {
	if len(places) == 0 {
		return nil
	}
	var b strings.Builder
	args := make([]driver.NamedValue, 0, 5*len(places))
	b.WriteString("INSERT OR REPLACE INTO places VALUES ")
	for k, ll := range places {
		if len(args) > 0 {
			b.WriteString(", ")
		}
		n := len(args)
		b.WriteString("(")
		for j, v := range []driver.Value{k.country, k.region, k.city, ll[0], ll[1]} {
			if j > 0 {
				b.WriteString(", ")
			}
			args = append(args, driver.NamedValue{Ordinal: n + j + 1, Value: v})
			b.WriteString("$")
			b.WriteString(strconv.Itoa(n + j + 1))
		}
		b.WriteString(")")
	}
	_, err := ex.ExecContext(ctx, b.String(), args)
	return err
}

// fillPlaces adds the cities to days rolled up before rollups had them,
// from the days' events while retention keeps them, so Places counts
// those days too. The first BuildRollups of a run calls it, in the
// builder's goroutine, so it never runs beside buildDay. It finds the
// days without city rows, then fills one day at a time, as buildDay
// rolls up, to keep its memory to a day's events; a day filled, or
// rolled up since, has its rows and isn't found again. Writes only mark
// days stale, and a stale day is rebuilt whole.
func (s *Store) fillPlaces(ctx context.Context) error {
	days, err := s.daysWithoutPlaces(ctx)
	if err != nil {
		return err
	}
	for i := 0; i < len(days); {
		j := i
		var p params
		var ids []string
		for ; j < len(days) && days[j].day.Equal(days[i].day); j++ {
			ids = append(ids, p.add(uint32(days[j].site)))
		}
		dayP := p.add(days[i].day)
		lo, hi := p.add(days[i].day), p.add(days[i].day.Add(day))
		scope := "site_id IN (" + strings.Join(ids, ", ") + ") AND ts >= " + lo + " AND ts < " + hi
		if err := s.fillDay(ctx, rollupSQL(dimPlace, dayP, scope), p); err != nil {
			return fmt.Errorf("%s: %w", days[i].day.Format(time.DateOnly), err)
		}
		i = j
	}
	return nil
}

// daysWithoutPlaces lists the rolled-up days with no city rows, by day.
func (s *Store) daysWithoutPlaces(ctx context.Context) ([]siteDay, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	rows, err := s.db.QueryContext(ctx, `SELECT site_id, day::TIMESTAMP AS day FROM rollup_days WHERE NOT stale
EXCEPT SELECT DISTINCT site_id, day::TIMESTAMP FROM rollups WHERE dim = '`+string(dimPlace)+`'
ORDER BY day, site_id`)
	if err != nil {
		return nil, err
	}
	var out []siteDay
	for rows.Next() {
		var sd siteDay
		var site uint32
		if err := rows.Scan(&site, &sd.day); err != nil {
			_ = rows.Close()
			return nil, err
		}
		sd.site = int64(site)
		out = append(out, sd)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// fillDay writes one day's city rows.
func (s *Store) fillDay(ctx context.Context, sel string, p params) error {
	s.gate.RLock()
	defer s.gate.RUnlock()
	_, err := s.db.ExecContext(ctx, "INSERT INTO rollups "+sel, p...)
	return err
}

// knowPlaces remembers places once their write has committed.
func (s *Store) knowPlaces(places map[placeKey][2]float64) {
	if len(s.places)+len(places) > maxKnownPlaces {
		s.places = map[placeKey]struct{}{}
	}
	for k := range places {
		s.places[k] = struct{}{}
	}
}

// Places implements analytics.Store: the range's cities with most
// visitors, at most MaxPlaces, leaving out those without coordinates
// (located before the store kept them).
func (s *Store) Places(ctx context.Context, q analytics.PlacesQuery) ([]analytics.Place, error) {
	rows, err := s.Breakdown(ctx, analytics.BreakdownQuery{Query: q.Query, Dimension: dimPlace, Limit: analytics.MaxPlaces})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Value
	}
	s.gate.RLock()
	defer s.gate.RUnlock()
	found, err := s.db.QueryContext(ctx, `SELECT `+placeExpr+`, lat, lon FROM places
WHERE `+placeExpr+` IN (SELECT unnest(string_split($1, chr(10))))`, strings.Join(keys, "\n"))
	if err != nil {
		return nil, err
	}
	at := make(map[string][2]float64, len(rows))
	for found.Next() {
		var k string
		var ll [2]float64
		if err := found.Scan(&k, &ll[0], &ll[1]); err != nil {
			_ = found.Close()
			return nil, err
		}
		at[k] = ll
	}
	if err := errors.Join(found.Err(), found.Close()); err != nil {
		return nil, err
	}
	out := make([]analytics.Place, 0, len(at))
	for _, r := range rows {
		ll, ok := at[r.Value]
		if !ok {
			continue
		}
		country, rest, _ := strings.Cut(r.Value, "|")
		region, city, _ := strings.Cut(rest, "|")
		out = append(out, analytics.Place{Country: country, Region: region, City: city, Lat: ll[0], Lon: ll[1], Visitors: r.Visitors})
	}
	return out, nil
}

// City is a city as the store names it: its country's ISO code, region
// and name, as the location database gave them.
type City struct{ Country, Region, City string }

// CityFinder looks cities up by name (geo.DB.Cities), leaving out those
// it can't place.
type CityFinder func(ctx context.Context, want map[City]bool) (map[City][2]float64, error)

// FindCities has the rollup builder place the cities it counts without
// coordinates with find (FillCoordinates): on its next pass, which this
// starts, and again after each call. serve calls it at start and when a
// new location database is in.
func (s *Store) FindCities(find CityFinder) {
	s.cities.Store(&find)
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// FillCoordinates gives the cities the rollups count but the places table
// has no coordinates for theirs, from find: cities seen before the store
// kept coordinates, which the Globe would otherwise leave off its map.
// It reads them in name order after after, maxKnownPlaces at a time, and
// returns how many it placed and, when the batch was full, the name to
// go on after (next); "" when it has seen them all. Those find can't
// place are asked for again on the next round (FindCities). The rollup
// builder calls it after fillPlaces.
func (s *Store) FillCoordinates(ctx context.Context, find CityFinder, after string) (placed int, next string, err error) {
	want, next, err := s.citiesWithoutCoordinates(ctx, after)
	if err != nil || len(want) == 0 {
		return 0, next, err
	}
	found, err := find(ctx, want)
	if err != nil || len(found) == 0 {
		return 0, next, err
	}
	places := make(map[placeKey][2]float64, len(found))
	for c, ll := range found {
		if ll != [2]float64{} {
			places[placeKey{c.Country, c.Region, c.City}] = ll
		}
	}
	s.gate.RLock()
	defer s.gate.RUnlock()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, next, err
	}
	defer func() { _ = conn.Close() }()
	err = conn.Raw(func(c any) error {
		ex, ok := c.(driver.ExecerContext)
		if !ok {
			return errors.New("the database connection can't execute statements")
		}
		return writePlaces(ctx, ex, places)
	})
	if err != nil {
		return 0, next, err
	}
	return len(places), next, nil
}

// citiesWithoutCoordinates lists the cities rolled up that the places
// table doesn't have, in name order after after, at most maxKnownPlaces,
// and the last one's name when there may be more.
func (s *Store) citiesWithoutCoordinates(ctx context.Context, after string) (map[City]bool, string, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	rows, err := s.db.QueryContext(ctx, `SELECT value FROM (
    SELECT DISTINCT value FROM rollups WHERE dim = '`+string(dimPlace)+`'
        AND split_part(value, '|', 1) <> '' AND split_part(value, '|', 3) <> ''
    EXCEPT SELECT `+placeExpr+` FROM places
) WHERE value > $1 ORDER BY value LIMIT `+strconv.Itoa(maxKnownPlaces), after)
	if err != nil {
		return nil, "", err
	}
	want := map[City]bool{}
	n, last := 0, ""
	for rows.Next() {
		if err := rows.Scan(&last); err != nil {
			_ = rows.Close()
			return nil, "", err
		}
		n++
		parts := strings.SplitN(last, "|", 3)
		if len(parts) == 3 {
			want[City{parts[0], parts[1], parts[2]}] = true
		}
	}
	if n < maxKnownPlaces {
		last = ""
	}
	return want, last, errors.Join(rows.Err(), rows.Close())
}
