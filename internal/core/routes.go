package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics/bots"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sites"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// serverLocks is one lock per server, for work that takes turns on a
// server without holding up the others. The zero value is ready. Hold one
// server's at a time: two callers holding two could wait for each other.
type serverLocks struct {
	mu sync.Mutex
	of map[int64]*sync.Mutex
}

// hold waits for the server's lock and takes it; release gives it back.
func (l *serverLocks) hold(serverID int64) (release func()) {
	l.mu.Lock()
	lock := l.of[serverID]
	if lock == nil {
		if l.of == nil {
			l.of = map[int64]*sync.Mutex{}
		}
		lock = new(sync.Mutex)
		l.of[serverID] = lock
	}
	l.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

// applyRoutes renders the server's complete routing table from the DB and
// loads it atomically (ADR 0009). Every domain of a running service routes
// to its active release's host port, with the service's access protection
// (ADR 0030), its requests counted (ADR 0033) and, for hostnames of an
// analytics site, /_dock/a/* sent to the server's ingest tagged with the
// site, service and release (ADR 0037) and, unless the site's auto_script
// is off, the script added to their pages (ADR 0106), and the active
// release's security headers (ADR 0107); services that moved away are
// forwarded with the domains they had here, so without the ones generated
// under another server's base since (ADR 0063); a domain's paths go to their own services
// (domain_paths.go); redirect domains redirect, and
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
	defer c.routeLocks.hold(serverID)()
	return c.applyRoutesLocked(ctx, serverID, nil)
}

type routeOverride struct {
	port, release int64
	headers       bool
}

func (c *Core) applyRoutesLocked(ctx context.Context, serverID int64, override map[int64]routeOverride) error {
	err := c.writeRoutes(ctx, serverID, override)
	if err == nil || override == nil {
		c.routesWritten(serverID, err)
	}
	return err
}

const (
	routesRetryAfter     = 5 * time.Second
	routesRetryDoublings = 6
)

// routesFailed are the servers whose routes couldn't be written, each with
// when they are written again, first after after.
type routesFailed struct {
	mu      sync.Mutex
	after   time.Duration
	servers map[int64]*routesRetry
}

// routesRetry is a server whose routes couldn't be written.
type routesRetry struct {
	tries int
	timer *time.Timer
}

// routesWritten notes how writing a server's routes went. After a failure
// they are written again, with longer and longer waits, until that works;
// a server that is offline gets them when it reconnects.
func (c *Core) routesWritten(serverID int64, err error) {
	if err == nil {
		c.closeStaleHolds(serverID)
	}
	c.routesFailed.mu.Lock()
	defer c.routesFailed.mu.Unlock()
	r := c.routesFailed.servers[serverID]
	if err == nil || !c.online(serverID) {
		if r != nil {
			r.timer.Stop()
			delete(c.routesFailed.servers, serverID)
		}
		return
	}
	if r == nil {
		r = &routesRetry{}
		c.routesFailed.servers[serverID] = r
	} else {
		r.timer.Stop()
	}
	r.timer = c.afterCaught(c.routesFailed.after<<min(r.tries, routesRetryDoublings), "writing a server's routes again", func() { c.retryRoutes(serverID) })
	r.tries++
}

func (c *Core) retryRoutes(serverID int64) {
	if c.ctx.Err() != nil || !c.online(serverID) {
		return
	}
	c.goCounted("writing a server's routes again", func() {
		if err := c.applyRoutes(c.ctx, serverID); err != nil {
			c.log.Error("write a server's routes again", "server", serverID, "err", err)
			return
		}
		c.log.Info("a server's routes are in after a failure", "server", serverID)
	})
}

func (c *Core) writeRoutes(ctx context.Context, serverID int64, override map[int64]routeOverride) error {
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
	var newer []string
	if len(fwd) > 0 {
		srv, err := c.store.GetServer(ctx, serverID)
		if err != nil {
			return err
		}
		base = c.ingressOf(srv).baseDomain
		if newer, err = c.store.ListGeneratedSinceForwards(ctx, serverID); err != nil {
			return err
		}
	}
	for _, f := range fwd {

		if slices.Contains(newer, f.Hostname) && !underBase(f.Hostname, base) {
			continue
		}
		held[f.ServiceID] = true
		rows = append(rows, store.ListRoutableDomainsRow(f))
	}

	sorted.StableBy(rows, func(a, b store.ListRoutableDomainsRow) int { return cmp.Compare(a.ServiceID, b.ServiceID) })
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
	paths, err := c.routablePaths(ctx, serverID, rows, held)
	if err != nil {
		return err
	}
	all := slices.Clone(rows)
	for _, p := range paths {
		all = append(all, p.to)
	}
	traced, err := c.edgeTraced(ctx, all, override)
	if err != nil {
		return err
	}
	b := routeBuilder{c: c, override: override, held: held, holdPorts: holdPorts, sites: siteOf, traced: traced}
	routes := []node.Route{}

	type svcRoute struct {
		id         int64
		tunnelOnly bool
	}
	bySvc := map[svcRoute]int{}
	for _, d := range rows {
		tunnelOnly := viaTunnel[d.Hostname]
		if d.RedirectTo != "" {
			routes = append(routes, node.Route{Hostnames: []string{d.Hostname}, RedirectTo: d.RedirectTo, TunnelOnly: tunnelOnly})
			continue
		}
		d = b.live(d)
		if d.HostPort == 0 {
			continue
		}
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
			routes = append(routes, b.service(d, acc, tunnelOnly))
		}
		r := &routes[i]
		r.Hostnames = append(r.Hostnames, d.Hostname)
		b.count(r, d.Hostname, d.ServiceID, d)
	}
	for _, p := range paths {
		routes = append(routes, b.path(p, viaTunnel[p.owner.Hostname]))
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
	if err := c.runtime(serverID).ApplyRoutes(ctx, c.withControlRoutes(serverID, routes), slices.Concat(own, c.hostCerts.Route(rows, func(host string) bool {
		return viaTunnel[host] || sent[host] != 0 || slices.ContainsFunc(wild, func(w node.Certificate) bool { return wildcardCovers(w.Names[len(w.Names)-1], host) })
	}), wild)); err != nil {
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

type countedSite struct {
	id        int64
	script    bool
	downloads []string
	crawlers  bots.Rules
	forwarded bool
}

// routeBuilder makes the routes of a server's services from what
// applyRoutesLocked read about all of them.
type routeBuilder struct {
	c         *Core
	override  map[int64]routeOverride
	held      map[int64]bool
	holdPorts map[int64]int64
	sites     map[int64]countedSite
	traced    map[int64]string
}

// live is d with the release its service switches to, when it does.
func (b routeBuilder) live(d store.ListRoutableDomainsRow) store.ListRoutableDomainsRow {
	if o, ok := b.override[d.ServiceID]; ok {
		d.HostPort, d.ReleaseID, d.Stopped, d.Asleep, d.SecurityHeaders = o.port, o.release, false, false, o.headers
	}
	return d
}

// service is the route to d's service, without hostnames yet.
func (b routeBuilder) service(d store.ListRoutableDomainsRow, acc *node.Access, tunnelOnly bool) node.Route {
	held, port := b.held[d.ServiceID], d.HostPort
	if p, ok := b.holdPorts[d.ServiceID]; ok && held {
		port = p
	}
	r := node.Route{Upstream: fmt.Sprintf("127.0.0.1:%d", port), Key: routeKey(d.ServiceID), Access: acc, Traffic: !d.Stopped, TunnelOnly: tunnelOnly, Hold: held, QuietProbes: d.Sleepable,
		SecurityHeaders: d.SecurityHeaders, Trace: b.traced[d.ServiceID]}
	switch {
	case d.Stopped:
		r.Stopped = d.ServiceName
	case d.Asleep && !held:
		r.Wake = strconv.FormatInt(d.EnvironmentID, 10)
	}
	return r
}

// count has r's requests on hostname collect analytics for the site of
// the service the hostname belongs to, and follow its crawler rules.
func (b routeBuilder) count(r *node.Route, hostname string, of int64, d store.ListRoutableDomainsRow) {
	site, ok := b.sites[of]
	if !ok || d.Stopped {
		return
	}
	if !site.forwarded {
		addAnalyticsHost(r, hostname, node.AnalyticsHosts{Tag: fmt.Sprintf("%d.%d.%d", site.id, d.ServiceID, d.ReleaseID), Script: site.script, Downloads: site.downloads})
	}
	r.Crawlers = site.crawlers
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

// applyRoutesOf applies the routes of the servers in on, and of those that
// still forward one of services since it moved away.
func (c *Core) applyRoutesOf(ctx context.Context, on []int64, services ...int64) {
	servers := slices.Clone(on)
	var forwarding []int64
	for _, id := range services {
		fwd, err := c.store.ListServiceForwardServers(ctx, id)
		if err != nil {
			c.log.Error("list the servers forwarding a service", "service", id, "err", err)
			continue
		}
		servers, forwarding = append(servers, fwd...), append(forwarding, fwd...)
	}
	slices.Sort(servers)
	for _, srv := range slices.Compact(servers) {
		if err := c.applyRoutes(ctx, srv); err != nil {
			c.log.Error("apply routes", "server", srv, "err", err)
			continue
		}
		if !slices.Contains(forwarding, srv) {
			continue
		}
		if n, err := c.store.DeleteIdlePathForwards(ctx, srv); err != nil {
			c.log.Error("end the forwards of ended paths", "server", srv, "err", err)
		} else if n > 0 {
			c.ensureForwards(ctx, srv)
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
