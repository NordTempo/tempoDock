package store

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/NordTempo/tempoDock/internal/analytics"
)

// Servers implements analytics.Store (ADR 0118): which servers answered
// the range's visitors, city by city, and the median wait for their
// pages' first byte. It reads raw events, as filtered queries do, with
// approximate counts and medians that keep its memory small over a
// year: page views only, of events that know their server (written
// since the store recorded it). Cities come with the coordinates places
// keeps; one without any is left out of the routes but counts towards
// its server.
func (s *Store) Servers(ctx context.Context, q analytics.ServersQuery) (analytics.ServersResult, error) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if err := check(q.Query); err != nil {
		return analytics.ServersResult{}, err
	}
	var p params
	w := where(&p, q.Query, q.From, q.To)
	rows, err := s.db.QueryContext(ctx, `WITH g AS (
    SELECT server_id, country, region, city,
        approx_count_distinct(visitor_id)::BIGINT AS visitors,
        coalesce(approx_quantile(first_byte, 0.5) FILTER (WHERE first_byte > 0), 0)::UINTEGER AS fb,
        grouping(country) = 1 AS whole
    FROM events WHERE `+w+` AND kind = `+strconv.Itoa(int(analytics.KindPageview))+` AND server_id > 0
    GROUP BY GROUPING SETS ((server_id, country, region, city), (server_id))
)
SELECT g.server_id, g.country, g.region, g.city, g.visitors, g.fb, g.whole, pl.lat, pl.lon
FROM g LEFT JOIN places pl ON pl.country = g.country AND pl.region = g.region AND pl.city = g.city
WHERE g.whole OR pl.lat IS NOT NULL
ORDER BY g.whole DESC, g.visitors DESC, g.country, g.region, g.city
LIMIT `+strconv.Itoa(analytics.MaxRoutes+maxServers), p...)
	if err != nil {
		return analytics.ServersResult{}, err
	}
	defer func() { _ = rows.Close() }()
	var out analytics.ServersResult
	for rows.Next() {
		var (
			server                uint32
			country, region, city sql.NullString
			visitors              int64
			fb                    uint32
			whole                 bool
			lat, lon              sql.NullFloat64
		)
		if err := rows.Scan(&server, &country, &region, &city, &visitors, &fb, &whole, &lat, &lon); err != nil {
			return analytics.ServersResult{}, err
		}
		if whole {
			out.Servers = append(out.Servers, analytics.ServerLoad{Server: int64(server), Visitors: visitors, FirstByte: fb})
			continue
		}
		if len(out.Routes) == analytics.MaxRoutes {
			continue
		}
		out.Routes = append(out.Routes, analytics.Route{
			Place: analytics.Place{Country: country.String, Region: region.String, City: city.String,
				Lat: lat.Float64, Lon: lon.Float64, Visitors: visitors},
			Server: int64(server), FirstByte: fb,
		})
	}
	return out, rows.Err()
}

// maxServers bounds the servers a ServersResult lists: an install has a
// handful.
const maxServers = 256
