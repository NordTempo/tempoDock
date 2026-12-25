package sites

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Servers returns which servers answered a site's visitors, city by
// city, and how fast (ADR 0118), for the map's Servers layer, with each
// server's place on the map. It takes the dashboard's filters. Servers
// are named for platform operators only; others see where they are.
func (s *Service) Servers(ctx context.Context, site Site, q StatsQuery, operator bool) (apitypes.SiteServers, error) {
	if err := CheckFilters(q.Filters); err != nil {
		return apitypes.SiteServers{}, err
	}
	var err error
	if q.Filters, err = s.ServiceFilters(ctx, site, q.Filters); err != nil {
		return apitypes.SiteServers{}, err
	}
	from, to, err := q.Span(now())
	if err != nil {
		return apitypes.SiteServers{}, err
	}
	cl := s.d.Host.Client()
	if cl == nil {
		return apitypes.SiteServers{}, offline(AnalyticsOff)
	}
	res, err := cl.Servers(ctx, analytics.ServersQuery{Site: site.Row.ID, From: from, To: to, Filters: q.Filters})
	if errors.Is(err, analytics.ErrOffline) || errors.Is(err, analytics.ErrBusy) {
		return apitypes.SiteServers{}, offline("the analytics server is offline or busy; try again in a moment")
	}
	if err != nil {
		return apitypes.SiteServers{}, err
	}
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		return apitypes.SiteServers{}, err
	}
	byID := make(map[int64]store.Server, len(servers))
	for _, srv := range servers {
		byID[srv.ID] = srv
	}

	answered := make(map[int64]bool, len(res.Servers))
	for _, l := range res.Servers {
		answered[l.Server] = true
	}
	where := s.locate(ctx, cl, servers, answered)
	out := apitypes.SiteServers{Routes: make([]apitypes.Route, len(res.Routes)), Servers: make([]apitypes.SiteServer, 0, len(res.Servers))}
	for i, r := range res.Routes {
		out.Routes[i] = apitypes.Route{Country: r.Country, Region: r.Region, City: r.City, Lat: r.Lat, Lon: r.Lon,
			Visitors: r.Visitors, Server: r.Server, FirstByteMs: r.FirstByte}
	}
	for _, l := range res.Servers {
		srv, known := byID[l.Server]
		ss := apitypes.SiteServer{ID: l.Server, Visitors: l.Visitors, FirstByteMs: l.FirstByte, Removed: !known}
		if known {
			ss.Name = s.d.Host.ServerLabel(srv.Name, operator)
			if at, ok := where[srv.ID]; ok {
				ss.Country, ss.City, ss.Lat, ss.Lon = at.Country, at.City, &at.Lat, &at.Lon
			}
		}
		out.Servers = append(out.Servers, ss)
	}
	sorted.By(out.Servers, func(x, y apitypes.SiteServer) int {
		return cmp.Or(cmp.Compare(y.Visitors, x.Visitors), cmp.Compare(x.ID, y.ID))
	})
	return out, nil
}

func (s *Service) locate(ctx context.Context, cl *analytics.Client, servers []store.Server, which map[int64]bool) map[int64]analytics.Located {
	ips := make(map[int64][]string, len(servers))
	for _, srv := range servers {
		ips[srv.ID] = s.d.Host.PublicIPs(srv)
	}
	var ask []string
	s.mu.Lock()
	for id, list := range ips {
		if !which[id] {
			continue
		}
		for _, ip := range list {
			if _, ok := s.located[ip]; !ok && !slices.Contains(ask, ip) {
				ask = append(ask, ip)
			}
		}
	}
	s.mu.Unlock()

	var found []analytics.Located
	for batch := range slices.Chunk(ask, analytics.MaxLocate) {
		got, err := cl.Locate(ctx, analytics.LocateQuery{IPs: batch})
		if err != nil {
			s.d.Log.Warn("analytics: locate the servers for the map", "err", err)
			continue
		}
		found = append(found, got...)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	kept := make(map[string]analytics.Located, len(s.located)+len(found))
	for _, list := range ips {
		for _, ip := range list {
			if l, ok := s.located[ip]; ok {
				kept[ip] = l
			}
		}
	}
	for _, l := range found {
		if l.Lat != 0 || l.Lon != 0 {
			kept[l.IP] = l
		}
	}
	s.located = kept
	out := map[int64]analytics.Located{}
	for id, list := range ips {
		if !which[id] {
			continue
		}
		for _, ip := range list {
			if l := kept[ip]; l.Lat != 0 || l.Lon != 0 {
				out[id] = l
				break
			}
		}
	}
	return out
}
