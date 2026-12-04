package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strconv"
	"strings"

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
// builder's goroutine, so it never runs beside buildDay; a day it
// already filled, or rolled up since, has its rows and is left alone.
// Writes only mark days stale, and a stale day is rebuilt whole.
func (s *Store) fillPlaces(ctx context.Context) error {
	s.gate.RLock()
	defer s.gate.RUnlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO rollups
SELECT d.day, e.site_id, '`+string(dimPlace)+`', `+placeExpr+`, count(DISTINCT e.visitor_id), count(*)
FROM rollup_days d JOIN events e ON e.site_id = d.site_id AND e.ts >= d.day AND e.ts < d.day + INTERVAL 1 DAY
WHERE NOT d.stale AND NOT EXISTS (
    SELECT 1 FROM rollups r WHERE r.site_id = d.site_id AND r.day = d.day AND r.dim = '`+string(dimPlace)+`')
GROUP BY d.day, e.site_id, `+placeExpr)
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
