package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/NordTempo/tempoDock/internal/analytics/bots"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sites"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// applyRoutes renders the server's complete routing table from the DB and
// loads it atomically (ADR 0009). Every domain of a running service routes
// to its active release's host port, with the service's access protection
// (ADR 0030), its requests counted (ADR 0033) and, for hostnames of an
// analytics site, /_dock/a/* sent to the server's ingest tagged with the
// site, service and release (ADR 0037) and, unless the site's auto_script
// is off, the script added to their pages (ADR 0106), and the active
// release's security headers (ADR 0107); services that moved away are
// forwarded with their domains, except generated ones under another
// server's base (ADR 0063); redirect domains redirect, and
// those of a stopped service answer 503 saying so (ADR 0050), uncounted
// (2026-12-17-dock-answers-are-not-traffic.md). Those of an
// asleep environment ask the wake check first, and in environments that
// sleep Dock's uptime probes aren't counted (sleep.go). On a direct
// server, domains Dock routes through its Cloudflare tunnel are served
// to the tunnel only (ADR 0036). The server's base domain's wildcard
// certificate goes with them (ADR 0090, wildcards.go), and the orgs'
// uploaded certificates for the domains they cover (ADR 0112,
// certificates.go).
func (c *Core) applyRoutes(ctx context.Context, serverID int64) error {
	c.routesMu.Lock()
	defer c.routesMu.Unlock()
	return c.applyRoutesLocked(ctx, serverID, nil)
}

type routeOverride struct {
	port, release int64
	headers       bool
}

func (c *Core) applyRoutesLocked(ctx context.Context, serverID int64, override map[int64]routeOverride) error {
	c.routesChanged.Add(1)
	rows, err := c.store.ListRoutableDomains(ctx, serverID)
	if err != nil {
		return err
	}

	fwd, err := c.store.ListForwardedDomains(ctx, serverID)
	if err != nil {
		return err
	}
	held := c.heldServices()
	holdPorts := c.holdPorts(serverID)
	var base string
	if len(fwd) > 0 {
		srv, err := c.store.GetServer(ctx, serverID)
		if err != nil {
			return err
		}
		base = c.ingressOf(srv).baseDomain
	}
	for _, f := range fwd {

		if f.Generated && !underBase(f.Hostname, base) {
			continue
		}
		held[f.ServiceID] = true
		rows = append(rows, store.ListRoutableDomainsRow(f))
	}

	slices.SortStableFunc(rows, func(a, b store.ListRoutableDomainsRow) int { return cmp.Compare(a.ServiceID, b.ServiceID) })
	viaTunnel, err := c.tunnelOnlyHosts(ctx, serverID)
	if err != nil {
		return err
	}
	counted, err := c.store.ListAnalyticsServices(ctx, serverID)
	if err != nil {
		return err
	}
	// A counted service's site, by service (ADR 0104), whether its
	// pages get the script from Caddy (ADR 0106), and its crawler rules
	// (ADR 0123). A service this server forwards since it moved away
	// keeps its crawler rules here, but is counted where it runs.
	type countedSite struct {
		id        int64
		script    bool
		downloads []string
		crawlers  bots.Rules
		forwarded bool
	}
	siteOf := make(map[int64]countedSite, len(counted))
	if len(counted) > 0 {
		defaults, err := c.sites.Defaults(ctx)
		if err != nil {
			return err
		}
		for _, s := range counted {
			if s.ServiceID == nil {
				continue
			}
			if _, ok := siteOf[*s.ServiceID]; ok && s.Forwarded {
				continue
			}
			set := sites.Merge(defaults, sites.Overrides(store.Site{Settings: s.Settings}))
			siteOf[*s.ServiceID] = countedSite{s.SiteID, sites.AddsScript(set), *set.Downloads, sites.CrawlerRules(set), s.Forwarded}
		}
	}
	traced, err := c.edgeTraced(ctx, rows, override)
	if err != nil {
		return err
	}
	routes := []node.Route{}

	type svcRoute struct {
		id         int64
		tunnelOnly bool
	}
	bySvc := map[svcRoute]int{}
	for _, d := range rows {
		tunnelOnly := viaTunnel[d.Hostname]
		port, release, stopped, asleep, headers := d.HostPort, d.ReleaseID, d.Stopped, d.Asleep, d.SecurityHeaders
		if o, ok := override[d.ServiceID]; ok {

			port, release, stopped, asleep, headers = o.port, o.release, false, false, o.headers
		}
		switch {
		case d.RedirectTo != "":
			routes = append(routes, node.Route{Hostnames: []string{d.Hostname}, RedirectTo: d.RedirectTo, TunnelOnly: tunnelOnly})
		case port == 0:

		default:
			key := svcRoute{d.ServiceID, tunnelOnly}
			i, ok := bySvc[key]
			if !ok {
				acc, err := c.routeAccess(d)
				if err != nil {

					c.log.Error("service left out of routing", "domain", d.Hostname, "err", err)
					continue
				}
				i = len(routes)
				bySvc[key] = i
				if p, ok := holdPorts[d.ServiceID]; ok && held[d.ServiceID] {

					port = p
				}
				routes = append(routes, node.Route{Upstream: fmt.Sprintf("127.0.0.1:%d", port), Key: routeKey(d.ServiceID), Access: acc, Traffic: !stopped, TunnelOnly: tunnelOnly, Hold: held[d.ServiceID], QuietProbes: d.Sleepable,
					SecurityHeaders: headers})
				routes[i].Trace = traced[d.ServiceID]
				switch {
				case stopped:
					routes[i].Stopped = d.ServiceName
				case asleep && !held[d.ServiceID]:
					routes[i].Wake = strconv.FormatInt(d.EnvironmentID, 10)
				}
			}
			r := &routes[i]
			r.Hostnames = append(r.Hostnames, d.Hostname)

			if site, ok := siteOf[d.ServiceID]; ok && !stopped {
				if !site.forwarded {
					addAnalyticsHost(r, d.Hostname, node.AnalyticsHosts{Tag: fmt.Sprintf("%d.%d.%d", site.id, d.ServiceID, release), Script: site.script, Downloads: site.downloads})
				}
				r.Crawlers = site.crawlers
			}
		}
	}
	wild, err := c.serverCertificates(ctx, serverID)
	if err != nil {
		return err
	}

	serves := false
	if c.certs.Any() {
		srv, err := c.store.GetServer(ctx, serverID)
		if err != nil {
			return err
		}
		serves = c.servesUploads(srv)
	}
	own, sent := c.certs.Route(rows, viaTunnel, serves)
	if err := c.runtime(serverID).ApplyRoutes(ctx, c.withControlRoutes(serverID, routes), append(own, wild...)); err != nil {
		return err
	}
	c.certs.SetSent(serverID, sent)
	return nil
}

// routeKey names a service's routes across its releases (node.Route.Key),
// so a switch to a new release repoints the route without reloading
// Caddy (ADR 0091).
func routeKey(serviceID int64) string { return "s" + strconv.FormatInt(serviceID, 10) }

// tunnelOnlyHosts are the hostnames a direct server serves to its
// Cloudflare tunnel only: the domains Dock routes through it (ADR 0036),
// also when it is sent through its tunnel (ingressOf), where the rest
// stay on its public IP too. A hostname under its base domain reaches
// the IP through the base's wildcard record until its own record is in
// place, so it goes to the tunnel only once that is ready
// (routeReadyRecords). None on a server installed in tunnel mode, where
// everything comes through the tunnel.
func (c *Core) tunnelOnlyHosts(ctx context.Context, serverID int64) (map[string]bool, error) {
	c.cf.mu.Lock()
	connected := len(c.cf.conns) > 0
	c.cf.mu.Unlock()
	if !connected {
		return nil, nil
	}
	rows, err := c.store.ListServerCloudflareRecords(ctx, &serverID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	srv, err := c.store.GetServer(ctx, serverID)
	if err != nil {
		return nil, err
	}
	ing := c.ingressOf(srv)
	if ing.mode == apitypes.IngressCloudflareTunnel && !ing.listener {
		return nil, nil
	}
	hosts := make(map[string]bool, len(rows))
	for _, r := range rows {
		if atOrUnderBase(r.Hostname, ing.baseDomain) && !recordReady(r.Status) {
			continue
		}
		hosts[r.Hostname] = true
	}
	return hosts, nil
}

func addAnalyticsHost(r *node.Route, hostname string, group node.AnalyticsHosts) {
	for i := range r.Analytics {
		if r.Analytics[i].Tag == group.Tag {
			r.Analytics[i].Hostnames = append(r.Analytics[i].Hostnames, hostname)
			return
		}
	}
	group.Hostnames = []string{hostname}
	r.Analytics = append(r.Analytics, group)
}

func (c *Core) applySiteRoutes(ctx context.Context, on []int64, services ...int64) {
	servers := slices.Clone(on)
	for _, id := range services {
		fwd, err := c.store.ListServiceForwardServers(ctx, id)
		if err != nil {
			c.log.Error("list the servers forwarding a service", "service", id, "err", err)
			continue
		}
		servers = append(servers, fwd...)
	}
	slices.Sort(servers)
	for _, srv := range slices.Compact(servers) {
		if err := c.applyRoutes(ctx, srv); err != nil {
			c.log.Error("apply routes after changing sites", "server", srv, "err", err)
		}
	}
}

func (c *Core) applyAllRoutes(ctx context.Context) {
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		c.log.Error("apply routes on every server", "err", err)
		return
	}
	for _, s := range servers {
		if !c.online(s.ID) {
			continue
		}
		if err := c.applyRoutes(ctx, s.ID); err != nil {
			c.log.Error("apply routes", "server", s.Name, "err", err)
		}
	}
}
