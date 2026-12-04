package core

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// SiteServers returns which servers answered a site's visitors, city by
// city, and how fast (ADR 0118), for the map's Servers layer, with each
// server's place on the map. It takes the dashboard's filters. Servers
// are named for platform operators only; others see where they are.
func (c *Core) SiteServers(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SiteServers, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteServers{}, err
	}
	if err := checkFilters(q.Filters); err != nil {
		return apitypes.SiteServers{}, err
	}
	if q.Filters, err = c.serviceFilters(ctx, s, q.Filters); err != nil {
		return apitypes.SiteServers{}, err
	}
	from, to, err := q.span(now())
	if err != nil {
		return apitypes.SiteServers{}, err
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		return apitypes.SiteServers{}, errf(apitypes.CodeServerOffline, analyticsOff)
	}
	res, err := cl.Servers(ctx, analytics.ServersQuery{Query: analytics.Query{Site: s.site.ID, From: from, To: to, Filters: q.Filters}})
	if errors.Is(err, analytics.ErrOffline) || errors.Is(err, analytics.ErrBusy) {
		return apitypes.SiteServers{}, errf(apitypes.CodeServerOffline, "the analytics server is offline or busy; try again in a moment")
	}
	if err != nil {
		return apitypes.SiteServers{}, err
	}
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return apitypes.SiteServers{}, err
	}
	byID := make(map[int64]store.Server, len(servers))
	for _, srv := range servers {
		byID[srv.ID] = srv
	}
	// Only the servers that answered are placed: the rest aren't shown.
	answered := make(map[int64]bool, len(res.Servers))
	for _, l := range res.Servers {
		answered[l.Server] = true
	}
	where := c.locateServers(ctx, cl, servers, answered)
	out := apitypes.SiteServers{Routes: make([]apitypes.Route, len(res.Routes)), Servers: make([]apitypes.SiteServer, 0, len(res.Servers))}
	for i, r := range res.Routes {
		out.Routes[i] = apitypes.Route{Country: r.Country, Region: r.Region, City: r.City, Lat: r.Lat, Lon: r.Lon,
			Visitors: r.Visitors, Server: r.Server, FirstByteMs: r.FirstByte}
	}
	for _, l := range res.Servers {
		srv, known := byID[l.Server]
		ss := apitypes.SiteServer{ID: l.Server, Visitors: l.Visitors, FirstByteMs: l.FirstByte, Removed: !known}
		if known {
			ss.Name = c.serverLabel(srv.Name, a.Operator)
			if at, ok := where[srv.ID]; ok {
				ss.Country, ss.City, ss.Lat, ss.Lon = at.Country, at.City, &at.Lat, &at.Lon
			}
		}
		out.Servers = append(out.Servers, ss)
	}
	slices.SortFunc(out.Servers, func(x, y apitypes.SiteServer) int {
		return cmp.Or(cmp.Compare(y.Visitors, x.Visitors), cmp.Compare(x.ID, y.ID))
	})
	return out, nil
}

// locateServers returns where the store's location database puts each
// server, by its first public address it can place. A placed address is
// kept while a server has it; one the store couldn't place is asked
// again next time (the store may be older than Locate, or its location
// database not loaded yet). A server without a public address (one
// behind a tunnel) has no place. Only the servers in which are asked
// for and returned; the cache keeps every installed server's.
func (c *Core) locateServers(ctx context.Context, cl *analytics.Client, servers []store.Server, which map[int64]bool) map[int64]analytics.Located {
	ips := make(map[int64][]string, len(servers))
	for _, srv := range servers {
		ips[srv.ID] = c.installedIngress(srv).publicIPs
	}
	var ask []string
	c.analytics.mu.Lock()
	for id, list := range ips {
		if !which[id] {
			continue
		}
		for _, ip := range list {
			if _, ok := c.analytics.located[ip]; !ok && !slices.Contains(ask, ip) {
				ask = append(ask, ip)
			}
		}
	}
	c.analytics.mu.Unlock()
	// The store places MaxLocate addresses a request.
	var found []analytics.Located
	for batch := range slices.Chunk(ask, analytics.MaxLocate) {
		got, err := cl.Locate(ctx, analytics.LocateQuery{IPs: batch})
		if err != nil {
			c.log.Warn("analytics: locate the servers for the map", "err", err)
			continue
		}
		found = append(found, got...)
	}
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	// Every installed server's placed addresses: one no server has goes.
	kept := make(map[string]analytics.Located, len(c.analytics.located)+len(found))
	for _, list := range ips {
		for _, ip := range list {
			if l, ok := c.analytics.located[ip]; ok {
				kept[ip] = l
			}
		}
	}
	for _, l := range found {
		if l.Lat != 0 || l.Lon != 0 {
			kept[l.IP] = l
		}
	}
	c.analytics.located = kept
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
