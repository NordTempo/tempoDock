package core

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dnsconn"
	"github.com/NordTempo/tempoDock/internal/core/publicdomain"
	"github.com/NordTempo/tempoDock/internal/hostnames"
	"github.com/NordTempo/tempoDock/internal/httpkit"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// normalizeDomain is hostnames.Normalize for a service's domain, which may
// also be a wildcard: *.<name>, one "*" as the whole first label, which
// covers every name one level under <name> (ADR 0036, 2026-11-28
// amendment). Where a wildcard may be used is AddDomain's to decide.
func normalizeDomain(h string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	parent, wild := wildcardParent(h)
	if strings.Contains(parent, "*") {
		return "", invalid("%q is not a valid domain; a wildcard has a single * as its first label, like *.example.com", h)
	}
	if !wild {
		return hostnames.Normalize(h)
	}
	parent, err := hostnames.Normalize(parent)
	if err != nil {
		return "", err
	}
	if len(probeName("*."+parent)) > 253 {
		return "", invalid("%q is too long for a wildcard; its check visits a name under it, which must fit DNS's 253 characters", h)
	}
	return "*." + parent, nil
}

func wildcardParent(host string) (string, bool) {
	if parent, ok := strings.CutPrefix(host, "*."); ok {
		return parent, true
	}
	return host, false
}

func wildcardOf(host string) string {
	_, parent, _ := strings.Cut(host, ".")
	return "*." + parent
}

// ListDomains returns a service's domains with their status and the DNS
// records to create.
func (c *Core) ListDomains(ctx context.Context, a Actor, ref ServiceRef) ([]apitypes.Domain, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing domains")
	if err != nil {
		return nil, err
	}
	return c.domainsOf(ctx, a, ss)
}

func (c *Core) domainsOf(ctx context.Context, a Actor, ss svcScope) ([]apitypes.Domain, error) {
	rows, err := c.store.ListDomainsByService(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	ing, err := c.envIngress(ctx, ss.envScope)
	if err != nil {
		return nil, err
	}
	records, err := c.store.ListServiceCloudflareRecords(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	byDomain := make(map[int64]*store.CloudflareRecord, len(records))
	for i, r := range records {
		if r.DomainID != nil {
			byDomain[*r.DomainID] = &records[i]
		}
	}
	dnsRecords, err := c.store.ListServiceDNSRecords(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	dnsByDomain := make(map[int64]*store.DnsRecord, len(dnsRecords))
	for i, r := range dnsRecords {
		if r.DomainID != nil {
			dnsByDomain[*r.DomainID] = &dnsRecords[i]
		}
	}
	out := make([]apitypes.Domain, 0, len(rows))
	for _, d := range rows {
		dom := c.toDomain(ss, d, rows, ing)
		c.withRoute(&dom, byDomain[d.ID])
		c.withDNSRecord(&dom, dnsByDomain[d.ID], ing)
		out = append(out, dom)
	}
	return out, c.withPaths(ctx, a, ss, out)
}

const maxRedirectHops = 8

func (c *Core) checkRedirectLoop(ctx context.Context, host, target string) error {
	next := target
	for range maxRedirectHops {
		d, err := c.store.GetDomainByHostname(ctx, next)
		switch {
		case store.IsNotFound(err):
			return nil
		case err != nil:
			return err
		case d.RedirectTo == "":
			return nil
		case d.RedirectTo == host:
			return invalid("redirecting %s to %s would loop: %s redirects back to %s. Remove that redirect first, or redirect to another hostname", host, target, d.Hostname, host)
		}
		next = d.RedirectTo
	}
	return nil
}

func (c *Core) envIngress(ctx context.Context, es envScope) (serverIngress, error) {
	srv, err := c.store.GetServer(ctx, es.env.ServerID)
	if err != nil {
		return serverIngress{}, err
	}
	return c.ingressOf(srv), nil
}

// AddDomain adds any hostname to a service. It routes as soon as the
// service is running and the domain is verified (ADR 0042): a custom
// hostname once its TXT record proves the org controls it. DNS can be
// set up before or after.
func (c *Core) AddDomain(ctx context.Context, a Actor, ref ServiceRef, req apitypes.AddDomainRequest) (apitypes.DomainChange, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "adding a domain")
	if err != nil {
		return apitypes.DomainChange{}, err
	}
	host, err := normalizeDomain(req.Hostname)
	if err != nil {
		return apitypes.DomainChange{}, err
	}
	if _, wild := wildcardParent(host); wild {

		req.Cloudflare = true
		if req.RedirectTo != "" {
			return apitypes.DomainChange{}, invalid("a wildcard domain can't redirect; add it without a redirect, or redirect single hostnames")
		}
	}
	redirect := ""
	if req.RedirectTo != "" {
		if redirect, err = hostnames.Normalize(req.RedirectTo); err != nil {
			return apitypes.DomainChange{}, err
		}
		if redirect == host {
			return apitypes.DomainChange{}, invalid("a domain can't redirect to itself")
		}
		if err := c.checkRedirectLoop(ctx, host, redirect); err != nil {
			return apitypes.DomainChange{}, err
		}
	}
	var zone *store.CloudflareZone
	var dz *dnsconn.Zone
	if req.DNS && !req.Cloudflare {
		org := ss.project.OrgID
		srv, err := c.store.GetServer(ctx, ss.env.ServerID)
		if err != nil {
			return apitypes.DomainChange{}, err
		}
		if atOrUnderBase(host, c.ingressOf(srv).baseDomain) {
			org = 0
		}
		cf, d := c.managedZone(org, host)
		switch {
		case cf != nil:
			req.Cloudflare = true
		case d != nil:
			if dz, err = c.dnsZoneForDomain(ctx, ss, host); err != nil {
				return apitypes.DomainChange{}, err
			}
		default:
			return apitypes.DomainChange{}, c.noManagedZone(org, host)
		}
	}
	if req.Cloudflare {
		if zone, err = c.cloudflareZoneFor(ctx, a, ss, host); err != nil {
			return apitypes.DomainChange{}, err
		}
	}
	return c.addDomain(ctx, a, ss, host, redirect, false, zone, dz)
}

func (c *Core) cloudflareZoneFor(ctx context.Context, a Actor, ss svcScope, host string) (*store.CloudflareZone, error) {
	if err := c.checkNewDomain(ss, host); err != nil {
		return nil, err
	}
	claims, err := c.store.ListHostnameClaims(ctx, host)
	if err != nil {
		return nil, err
	}
	if err := checkClaims(claims, ss.project.OrgID, host); err != nil {
		return nil, err
	}
	srv, err := c.store.GetServer(ctx, ss.env.ServerID)
	if err != nil {
		return nil, err
	}
	if err := c.checkWildcard(srv, ss.project.OrgID, host); err != nil {
		return nil, err
	}
	z, err := c.prepareCloudflareDomain(ctx, a, srv, ss.project.OrgID, host)
	if err != nil {
		return nil, err
	}
	return &z, nil
}

func (c *Core) checkWildcard(srv store.Server, org int64, host string) error {
	parent, wild := wildcardParent(host)
	if !wild {
		return nil
	}
	if srv.ID != c.localID && c.nodes != nil && c.nodes.State(srv.ID).Hello.Protocol < remote.WildcardDomainProtocol {
		return invalid("server %s runs an older dock, which can't route wildcard domains; upgrade dock on it, then add %s again", srv.Name, host)
	}
	ing := c.ingressOf(srv)
	if slices.Contains(c.reservedBases(ing), parent) {
		return errf(apitypes.CodeHostnameTaken, "%s would cover every generated domain under the base domain %s; use a wildcard of your own zone", host, parent)
	}
	z, ok := c.zoneFor(org, parent)
	switch {
	case !ok:
		return invalid("a wildcard domain needs DNS Dock manages, and %s isn't in a Cloudflare zone this organization may use; connect its zone (`dock cloudflare add`), or add single hostnames", parent)
	case z.Name != parent:
		return invalid("%s is below the zone %s; Cloudflare's certificate covers *.%s only, so use that, or add single hostnames under %s", host, z.Name, z.Name, parent)
	}
	return nil
}

// GenerateDomain gives a service a hostname under the base domain of its
// environment's server: <service>-<project>[-<env>]-<random>.<base>
// (ADR 0087), a new random part on the rare clash. On a tunnel server
// whose base domain is in a zone Dock manages, it is routed through the
// tunnel like a domain from Cloudflare.
func (c *Core) GenerateDomain(ctx context.Context, a Actor, ref ServiceRef) (apitypes.DomainChange, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "adding a domain")
	if err != nil {
		return apitypes.DomainChange{}, err
	}
	srv, err := c.store.GetServer(ctx, ss.env.ServerID)
	if err != nil {
		return apitypes.DomainChange{}, err
	}
	base := c.ingressOf(srv).baseDomain
	if base == "" {
		return apitypes.DomainChange{}, invalid("the server has no base domain, so it can't generate hostnames; add your own domain, or ask a platform operator to set one")
	}
	prefix := ss.svc.Name + "-" + ss.project.Name
	if ss.env.Name != "production" {
		prefix += "-" + ss.env.Name
	}
	for range publicdomain.RandomTries {
		host := publicdomain.Label(prefix, publicdomain.NewRandomPart()) + "." + base
		exists, err := c.store.HostnameExists(ctx, host)
		if err != nil {
			return apitypes.DomainChange{}, err
		}
		if exists {
			continue
		}

		var zone *store.CloudflareZone
		if _, managed := c.zoneFor(0, host); managed && c.ingressOf(srv).mode == apitypes.IngressCloudflareTunnel {
			if zone, err = c.cloudflareZoneFor(ctx, a, ss, host); err != nil {
				return apitypes.DomainChange{}, err
			}
		}
		return c.addDomain(ctx, a, ss, host, "", true, zone, nil)
	}
	return apitypes.DomainChange{}, conflict("no free generated hostname under %s after %d tries; try again", base, publicdomain.RandomTries)
}

func (c *Core) checkNewDomain(ss svcScope, host string) error {
	if ss.svc.ArchivedAt != nil {
		return invalid("service %s is archived", ss)
	}
	return c.checkOwnHost(host)
}

func (c *Core) checkOwnHost(host string) error {
	switch {
	case host == c.cfg.Hooks.PublicHost:
		return errf(apitypes.CodeHostnameTaken, "%s is this server's webhook hostname ([hooks] public_host); use another hostname", host)
	case host == c.publicHost():
		return errf(apitypes.CodeHostnameTaken, "%s is Dock's own address (`dock address`); use another hostname", host)
	case c.publicSite(host) != 0:
		return errf(apitypes.CodeHostnameTaken, "%s is a site's public dashboard (`dock analytics site`); use another hostname", host)
	}
	if _, ok := c.statusPageHost(host); ok {
		return errf(apitypes.CodeHostnameTaken, "%s is a status page's address (`dock status-page list`); use another hostname", host)
	}
	return nil
}

// addDomain adds host to a service; zone, when set, is the Cloudflare
// zone Dock routes it through the server's tunnel from (ADR 0036). A
// chosen name the platform keeps under the base domain is refused
// (reservedHostErr). A
// claim that needs no proof (needsProof) is verified at once, and other
// orgs' unverified claims on host lose; any other waits for its TXT
// record (proveDomain).
func (c *Core) addDomain(ctx context.Context, a Actor, ss svcScope, host, redirect string, generated bool, zone *store.CloudflareZone, dz *dnsconn.Zone) (apitypes.DomainChange, error) {
	if err := c.checkNewDomain(ss, host); err != nil {
		return apitypes.DomainChange{}, err
	}
	ing, err := c.envIngress(ctx, ss.envScope)
	if err != nil {
		return apitypes.DomainChange{}, err
	}
	if !generated {
		if err := reservedHostErr(a, host, c.reservedBases(ing)...); err != nil {
			return apitypes.DomainChange{}, err
		}
	}
	params := store.CreateDomainParams{Hostname: host, ServiceID: ss.svc.ID, Generated: generated, RedirectTo: redirect}
	if needsProof(a, host, generated, zone != nil || dz != nil, ing) {
		params.VerifyToken = newVerifyToken()
	} else {
		t := now()
		params.VerifiedAt = &t
	}
	var d store.Domain
	var lost []int64
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		svc, err := q.GetService(ctx, ss.svc.ID)
		if err := cmp.Or(err, stillIn(ss, svc)); err != nil {
			return err
		}
		claims, err := q.ListHostnameClaims(ctx, host)
		if err != nil {
			return err
		}
		if err := checkClaims(claims, ss.project.OrgID, host); err != nil {
			return err
		}
		if redirect, err := q.RedirectHostnameExists(ctx, host); err != nil {
			return err
		} else if redirect {
			return errf(apitypes.CodeHostnameTaken, "%s is a Cloudflare redirect; remove the redirect first (its level's Cloudflare page, or `dock cloudflare redirects remove %s`)", host, host)
		}
		if d, err = q.CreateDomain(ctx, params); err != nil {
			return err
		}
		if d.VerifiedAt != nil {
			if lost, err = outclaim(ctx, q, d, claims); err != nil {
				return err
			}
		}
		if dz != nil {
			// Dock points it at the server's addresses (ADR
			// 2026-12-16-dns-providers).
			saved, err := q.SaveDNSRecord(ctx, store.SaveDNSRecordParams{
				Hostname: host, DomainID: &d.ID, ConnectionID: dz.ConnectionID, ZoneID: dz.ZoneID, ZoneName: dz.Name, UpdatedAt: now(),
			})
			if err == nil && saved == 0 {
				return errf(apitypes.CodeHostnameTaken, "Dock keeps the records of %s for another domain already; use another hostname", host)
			}
			return err
		}
		if zone == nil {
			return nil
		}
		// Dock routes it through the server's tunnel (ADR 0036). A
		// live domain's record with another connection, maybe another
		// org's, is never taken over.
		saved, err := q.SaveCloudflareRecord(ctx, store.SaveCloudflareRecordParams{
			Hostname: host, DomainID: &d.ID, ServerID: &ss.env.ServerID,
			ConnectionID: zone.ConnectionID, ZoneID: zone.ZoneID, UpdatedAt: now(),
		})
		if err == nil && saved == 0 {
			return errf(apitypes.CodeHostnameTaken, "Dock routes %s through Cloudflare for another domain already; use another hostname", host)
		}
		return err
	})
	if store.IsUnique(err) {
		return apitypes.DomainChange{}, errf(apitypes.CodeHostnameTaken, "%s is already in use by a service; a hostname can belong to only one service", host)
	}
	if err != nil {
		return apitypes.DomainChange{}, err
	}
	c.audit(ctx, a, "domain.add", &ss.project, &ss.env, ss.String(), "added domain "+host)
	c.tellLosers(ctx, host, lost)
	if zone != nil {
		c.kickCloudflare()
	}
	if dz != nil {
		c.dnsConns.Kick()
	}

	var out apitypes.DomainChange

	if out.Release, err = c.routeNew(ctx, a, ss, redirect == ""); err != nil {
		return out, err
	}
	c.kickDomains()
	if d.VerifiedAt != nil && redirect == "" {
		c.autoUptimeChecks(ctx, ss, host)
	}
	rows, err := c.store.ListDomainsByService(ctx, ss.svc.ID)
	if err != nil {
		return out, err
	}
	out.Domain = c.toDomain(ss, d, rows, ing)
	if r, err := c.store.GetCloudflareRecord(ctx, host); err == nil {
		c.withRoute(&out.Domain, &r)
	}
	if r, err := c.store.GetDNSRecord(ctx, host); err == nil {
		c.withDNSRecord(&out.Domain, &r, ing)
	}
	c.publish(ss, apitypes.Event{Type: apitypes.EventDomain, Domain: &out.Domain})
	return out, nil
}

// routeNew routes a service's new address. A service that runs without a
// published port needs one when serves (the address doesn't redirect):
// it is deployed again, and that release's cutover routes it.
func (c *Core) routeNew(ctx context.Context, a Actor, ss svcScope, serves bool) (*apitypes.Release, error) {
	if active, err := c.store.GetActiveRelease(ctx, ss.svc.ID); err == nil && active.HostPort == 0 && serves {
		rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceConfig})
		if err == nil {
			r, err := c.toRelease(ctx, ss, rel, false)
			return &r, err
		}
		if CodeOf(err) != apitypes.CodeDeployInProgress {
			return nil, err
		}
	}
	if err := c.applyRoutes(ctx, ss.env.ServerID); err != nil {
		c.log.Error("apply routes after adding an address", "service", ss.String(), "err", err)
	}
	return nil, nil
}

// RemoveDomain removes a hostname from a service and its routes, and the
// DNS record Dock made for it. Its paths go with it.
func (c *Core) RemoveDomain(ctx context.Context, a Actor, ref ServiceRef, hostname string) error {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "removing a domain")
	if err != nil {
		return err
	}
	host, err := normalizeDomain(hostname)
	if err != nil {
		return err
	}
	d, err := c.store.GetServiceDomain(ctx, store.GetServiceDomainParams{Hostname: host, ServiceID: ss.svc.ID})
	if store.IsNotFound(err) {
		return notFound("%s is not a domain of %s", host, ss)
	}
	if err != nil {
		return err
	}
	paths, err := c.store.ListProjectDomainPaths(ctx, ss.project.ID)
	if err != nil {
		return err
	}
	// Dock deletes the DNS record it made for it (ADR 0036).
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.SetDomainRecordAbsent(ctx, store.SetDomainRecordAbsentParams{UpdatedAt: now(), DomainID: &d.ID}); err != nil {
			return err
		}
		if err := q.SetDomainDNSRecordAbsent(ctx, store.SetDomainDNSRecordAbsentParams{UpdatedAt: now(), DomainID: &d.ID}); err != nil {
			return err
		}
		return q.DeleteDomain(ctx, d.ID)
	})
	if err != nil {
		return err
	}
	c.kickCloudflare()
	c.dnsConns.Kick()
	c.hostCerts.Remove(ctx, d.ID, host)
	c.applyRoutesOf(ctx, []int64{ss.env.ServerID}, ss.svc.ID)
	c.audit(ctx, a, "domain.remove", &ss.project, &ss.env, ss.String(), "removed domain "+host)
	c.uptime.DropHost(ctx, ss.svc.ID, host)
	for _, p := range paths {
		if p.Hostname != host || p.DomainServiceID != ss.svc.ID || p.ServiceID == ss.svc.ID {
			continue
		}
		c.uptime.DropHost(ctx, p.ServiceID, host)
		if to, err := c.scopeOf(ctx, p.ServiceID); err == nil && to.project.ID != ss.project.ID {
			c.audit(ctx, a, "domain.path_remove", &to.project, &to.env, to.String(), fmt.Sprintf("removed %s%s with its domain, which another project had", host, p.Path))
		}
	}
	dom := c.toDomain(ss, d, nil, serverIngress{})
	c.checksMu.Lock()
	delete(c.checks, d.ID)
	c.checksMu.Unlock()
	c.publish(ss, apitypes.Event{Type: apitypes.EventDomain, Domain: &dom, Message: "removed"})
	return nil
}

// AllowCertificate answers the local Caddy's on-demand TLS `ask`: only
// verified hostnames of non-archived services on this server get
// certificates.
// Remote servers answer their own Caddy from their last routes.
func (c *Core) AllowCertificate(ctx context.Context, hostname string) (bool, error) {
	host, err := hostnames.Normalize(hostname)
	if err != nil {
		return false, nil
	}
	if covered, err := c.localWildcardCovers(ctx, host); covered || err != nil {
		return false, err // Caddy serves the base domain's wildcard there (ADR 0090)
	}
	if host == c.cfg.Hooks.PublicHost || host == c.publicHost() || c.publicSite(host) != 0 {
		return true, nil // the webhook route (ADR 0018), Dock's address (ADR 0029), a public dashboard (ADR 0037)
	}
	if p, ok := c.statusPageHost(host); ok {
		return p.published && c.cfg.Status.Listen != "", nil // a status page (ADR 0073)
	}
	d, err := c.store.GetDomainByHostname(ctx, host)
	if store.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ss, err := c.scopeOf(ctx, d.ServiceID)
	if err != nil {
		return false, err
	}
	if ss.svc.ArchivedAt != nil || ss.env.ServerID != c.localID {
		return false, nil
	}
	if _, own := c.certs.Served(c.localID, ss.project.OrgID, host); own || c.hostCerts.Has(ss.project.OrgID, host) {
		return false, nil // Caddy serves the org's uploaded certificate (ADR 0112), or the domain's own
	}
	// Served to the Cloudflare tunnel only: Cloudflare's edge has its
	// certificate (ADR 0036).
	if r, err := c.store.GetCloudflareRecord(ctx, host); err == nil && r.Want == cfPresent {
		return false, nil
	} else if err != nil && !store.IsNotFound(err) {
		return false, err
	}
	return true, nil
}

func (c *Core) toDomain(ss svcScope, d store.Domain, siblings []store.Domain, ing serverIngress) apitypes.Domain {
	out := apitypes.Domain{
		Hostname: d.Hostname, URL: ing.scheme() + d.Hostname, Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
		Generated: d.Generated, RedirectTo: d.RedirectTo, Status: apitypes.DomainStatus(d.Status),
		StatusReason: d.StatusReason, DNSRecords: []apitypes.DNSRecord{}, CreatedAt: d.CreatedAt,
		Verified: d.VerifiedAt != nil, Private: d.Private,
	}
	if !out.Verified {
		rec := verifyRecord(d)
		out.Verification = &rec
	}
	c.checksMu.Lock()
	if check, ok := c.checks[d.ID]; ok {
		out.CheckedAt, out.ResolvedIPs, out.LocalIP = &check.at, check.resolved, check.localIP
	}
	c.checksMu.Unlock()

	if out.Verified && ing.mode == apitypes.IngressDirect && !ing.plainHTTP && c.takesUploads(ss.env.ServerID) {
		if dc, ok := c.certs.Served(ss.env.ServerID, ss.project.OrgID, d.Hostname); ok {
			out.Certificate = &dc
		}
	}
	if d.Generated && underBase(d.Hostname, ing.baseDomain) {
		return out
	}
	if ing.mode == apitypes.IngressCloudflareTunnel {
		if ing.tunnel != "" {
			out.DNSRecords = append(out.DNSRecords, apitypes.DNSRecord{Type: "CNAME", Name: d.Hostname, Value: ing.tunnel})
		}
	} else {
		ips := ing.publicIPs
		if d.Private {
			ips = reachableIPs(ing)
		}
		for _, ip := range ips {
			out.DNSRecords = append(out.DNSRecords, apitypes.DNSRecord{Type: ipRecordType(ip), Name: d.Hostname, Value: ip})
		}
	}

	if _, wild := wildcardParent(d.Hostname); !wild && strings.Count(d.Hostname, ".") >= 2 {
		for _, s := range siblings {
			if s.Generated {
				out.DNSRecords = append(out.DNSRecords, apitypes.DNSRecord{Type: "CNAME", Name: d.Hostname, Value: s.Hostname})
				break
			}
		}
	}
	return out
}

func wildcardRecords(ing serverIngress) string {
	name := "*." + ing.baseDomain
	if len(ing.publicIPs) == 0 {
		return name + " pointing at this server"
	}
	recs := make([]string, len(ing.publicIPs))
	for i, ip := range ing.publicIPs {
		recs[i] = name + " " + ipRecordType(ip) + " " + ip
	}
	return strings.Join(recs, " and ")
}

func (c *Core) routeReady(hostname string) {
	c.checksMu.Lock()
	if c.routed == nil {
		c.routed = map[string]bool{}
	}
	c.routed[hostname] = true
	c.checksMu.Unlock()
	c.kickDomains()
}

func (c *Core) kickDomains() {
	select {
	case c.domainKick <- struct{}{}:
	default:
	}
}

const (
	domainCheckMin   = 5 * time.Second
	domainCheckMax   = 5 * time.Minute
	domainBurstEvery = 2 * time.Second
	domainBurstFor   = time.Minute

	domainServerTimeout = time.Minute
)

// domainSchedule is when one domain is checked next.
type domainSchedule struct {
	added, next       time.Time
	delay             time.Duration
	dnsOK, burst      time.Time
	verified, working bool
}

// saw takes in the domain as it is stored now. routed is whether its route
// was just loaded.
func (b *domainSchedule) saw(d store.Domain, routed bool, now time.Time) {
	working, verified := d.Status == string(apitypes.DomainActive), d.VerifiedAt != nil
	if b.delay == 0 || !b.added.Equal(d.CreatedAt) {
		*b = domainSchedule{added: d.CreatedAt, delay: domainCheckMin, verified: verified}
	}
	if working != b.working {
		b.working, b.delay, b.next = working, domainCheckMin, now.Add(domainCheckMin)
		if working {
			b.next = now.Add(domainCheckMax)
		}
	}
	if verified != b.verified {
		b.verified, b.delay, b.next = verified, domainCheckMin, time.Time{}
	}
	if routed && !working {
		b.burst, b.delay, b.next = now.Add(domainBurstFor), domainBurstEvery, time.Time{}
	}
}

// checked plans the next check after one. same is whether a domain that
// worked still does.
func (b *domainSchedule) checked(same bool, now time.Time) {
	b.next = now.Add(b.delay)
	switch {
	case same:
		b.next = now.Add(domainCheckMax)
	case b.working:
	case now.Before(b.burst):
	case b.delay < domainCheckMin:
		b.delay = domainCheckMin
	default:
		b.delay = min(b.delay*2, domainCheckMax)
	}
}

func (c *Core) checkDomains() {
	defer c.wg.Done()
	type check struct {
		d store.Domain
		b *domainSchedule
	}
	state := map[int64]*domainSchedule{}
	for {
		c.checksMu.Lock()
		routed := c.routed
		c.routed = nil
		c.checksMu.Unlock()
		pending, err := c.store.ListPendingDomains(c.ctx)
		if err != nil && c.ctx.Err() == nil {
			c.log.Error("list pending domains", "err", err)
		}
		seen := map[int64]bool{}

		byServer := map[int64][]check{}
		for _, d := range pending {
			seen[d.ID] = true
			b := state[d.ID]
			if b == nil {
				b = &domainSchedule{}
				state[d.ID] = b
			}
			b.saw(d, routed[d.Hostname], time.Now())
			if !time.Now().Before(b.next) {
				var server int64
				if ss, err := c.scopeOf(c.ctx, d.ServiceID); err == nil {
					server = ss.env.ServerID
				}
				byServer[server] = append(byServer[server], check{d, b})
			}
		}
		groups := slices.Collect(maps.Values(byServer))
		fanOut(c.ctx, len(groups), domainServerTimeout, func(ctx context.Context, i int) {
			for _, ch := range groups[i] {

				same := false
				c.safely("checking a domain", func() {
					if same = ch.b.working && !c.changedAtHome(ctx, ch.d); !same {
						c.checkDomain(ctx, ch.d, &ch.b.dnsOK)
					}
				})
				ch.b.checked(same, time.Now())
			}
		})
		var wake time.Time
		for _, d := range pending {
			if b := state[d.ID]; wake.IsZero() || b.next.Before(wake) {
				wake = b.next
			}
		}
		for id := range state {
			if !seen[id] {
				delete(state, id)
			}
		}
		var timer <-chan time.Time
		var t *time.Timer
		if !wake.IsZero() {
			t = time.NewTimer(time.Until(wake))
			timer = t.C
		}
		select {
		case <-c.ctx.Done():
		case <-c.domainKick:
		case <-timer:
		}
		if t != nil {
			t.Stop()
		}
		if c.ctx.Err() != nil {
			return
		}
	}
}

func (c *Core) holdDomainCheck(ctx context.Context, id int64) (release func(), ok bool) {
	for {
		c.checksMu.Lock()
		running, busy := c.checking[id]
		if !busy {
			done := make(chan struct{})
			c.checking[id] = done
			c.checksMu.Unlock()
			return func() {
				c.checksMu.Lock()
				delete(c.checking, id)
				c.checksMu.Unlock()
				close(done)
			}, true
		}
		c.checksMu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return nil, false
		}
	}
}

// changedAtHome reports whether a domain that worked on its server's
// network only now reaches it from everywhere, or lost the certificate it
// had. Anything else, a failed lookup too, leaves it as it is.
func (c *Core) changedAtHome(ctx context.Context, d store.Domain) bool {
	ss, err := c.scopeOf(ctx, d.ServiceID)
	if err != nil {
		return false
	}
	ing, err := c.envIngress(ctx, ss.envScope)
	if err != nil {
		return false
	}
	check, err := c.runtime(ss.env.ServerID).CheckDomain(ctx, probeName(d.Hostname), "")
	return err == nil && check.DNSOK && (!check.Private || !check.CertificateOK && !ing.plainHTTP)
}

type domainCheck struct {
	at       time.Time
	resolved []string
	localIP  string
}

const certPatience = 10 * time.Minute

func (c *Core) checkDomain(ctx context.Context, d store.Domain, dnsOK *time.Time) {

	release, ok := c.holdDomainCheck(ctx, d.ID)
	if !ok {
		return
	}
	defer release()
	d, err := c.store.GetServiceDomain(ctx, store.GetServiceDomainParams{Hostname: d.Hostname, ServiceID: d.ServiceID})
	if err != nil {
		return
	}
	ss, err := c.scopeOf(ctx, d.ServiceID)
	if err != nil || ss.svc.ArchivedAt != nil {
		return
	}
	ing, err := c.envIngress(ctx, ss.envScope)
	if err != nil {
		return
	}
	if d.VerifiedAt == nil {
		status, reason, ok := c.proveDomain(ctx, ss, &d)
		if ctx.Err() != nil {
			return
		}
		if !ok {
			c.saveDomainStatus(ctx, ss, ing, d, status, reason, false, nil)
			return
		}
	}
	// A domain Dock routes through the server's tunnel (ADR 0036).
	var route *store.CloudflareRecord
	if r, rerr := c.store.GetCloudflareRecord(ctx, d.Hostname); rerr == nil && r.Want == cfPresent {
		route = &r
	}
	var zone string
	if route != nil {
		if !recordReady(route.Status) {

			*dnsOK = time.Time{}
			c.saveDomainStatus(ctx, ss, ing, d, apitypes.DomainWaitingForDNS, routeSetupReason(*route), false, route)
			return
		}
		zone = c.zoneName(route.ZoneID)
	}
	// A domain whose records Dock keeps at another DNS provider (ADR
	// 2026-12-16-dns-providers): checked once they are in, at the zone.
	var records *store.DnsRecord
	if route == nil {
		if r, rerr := c.store.GetDNSRecord(ctx, d.Hostname); rerr == nil && r.Want == cfPresent {
			records = &r
		}
	}
	if records != nil {
		if records.Status != "ok" {
			*dnsOK = time.Time{}
			reason := "Dock is adding its DNS records"
			if records.Status == "error" {
				reason = "Dock couldn't add its DNS records: " + records.Reason
			}
			c.saveDomainStatus(ctx, ss, ing, d, apitypes.DomainWaitingForDNS, reason, false, nil)
			return
		}
		zone = records.ZoneName
	}
	check, err := c.runtime(ss.env.ServerID).CheckDomain(ctx, probeName(d.Hostname), zone)
	status, private := apitypes.DomainStatus(d.Status), check.Private || err != nil && d.Private
	var reason string
	switch {
	case ctx.Err() != nil:
		return
	case err != nil:
		reason = "could not check: " + c.nodeErr(ss.env.ServerID, err).Error()
	case !check.DNSOK:
		*dnsOK = time.Time{}
		status = apitypes.DomainWaitingForDNS
		reason = check.Error
		switch {
		case private:
			reason += rightAddresses(check.LocalIP, ing)
		case route != nil:

			reason = fmt.Sprintf("%s doesn't reach this server through its Cloudflare tunnel yet; DNS can take a minute, else check that dock-cloudflared runs on it", d.Hostname)
		case records != nil:
			reason = fmt.Sprintf("%s doesn't resolve to this server at its zone's name servers yet; the provider can take a few minutes to serve the records Dock added", d.Hostname)
		case len(check.ResolvedIPs) == 0 && underBase(d.Hostname, ing.baseDomain):

			reason = fmt.Sprintf("%s has no DNS records yet; add the wildcard record %s, which covers every generated domain on this server", d.Hostname, wildcardRecords(ing))
			if d.Generated && c.hasIdleTunnel(ctx, ss.env.ServerID) {
				reason = fmt.Sprintf("%s has no DNS records yet; this server has a Cloudflare tunnel it doesn't use: a platform operator can switch it on (`dock server update <server> --tunnel`), and Dock adds the records itself. Or add the wildcard record %s", d.Hostname, wildcardRecords(ing))
			}
		case reason == "":
			reason = fmt.Sprintf("%s resolves to %v; expected %v", d.Hostname, check.ResolvedIPs, check.ExpectedIPs)
		}
	case ing.plainHTTP || check.CertificateOK:
		status, reason = apitypes.DomainActive, ""
	case check.Error != "":
		status, reason = apitypes.DomainError, check.Error
	case private:
		status, reason = c.privateCertificate(ctx, ss.project.OrgID, d, ing)
	case dnsOK.IsZero() || time.Since(*dnsOK) < certPatience:
		if dnsOK.IsZero() {
			*dnsOK = time.Now()
		}
		status, reason = apitypes.DomainIssuingCertificate, ""
	default:
		status, reason = apitypes.DomainError, fmt.Sprintf("no certificate after %s; check that ports 80 and 443 reach this server and see Caddy's log", certPatience)
	}
	if err == nil {
		c.checksMu.Lock()
		c.checks[d.ID] = domainCheck{at: now(), resolved: slices.Clone(check.ResolvedIPs), localIP: check.LocalIP}
		c.checksMu.Unlock()
	}
	c.saveDomainStatus(ctx, ss, ing, d, status, reason, private, route)
}

func rightAddresses(localIP string, ing serverIngress) string {
	var ways []string
	if localIP != "" {
		ways = append(ways, localIP+" for your network")
	}
	if public := reachableIPs(ing); len(public) > 0 {
		ways = append(ways, strings.Join(public, " and ")+" for everyone")
	}
	if len(ways) == 0 {
		return ""
	}
	return "; point it at " + strings.Join(ways, ", or at ")
}

func reachableIPs(ing serverIngress) []string {
	return slices.DeleteFunc(slices.Clone(ing.publicIPs), func(s string) bool {
		ip, err := netip.ParseAddr(s)
		return err != nil || !httpkit.IsPublicAddr(ip)
	})
}

func probeName(host string) string {
	if parent, wild := wildcardParent(host); wild {
		return "dock-check-" + publicdomain.NewRandomPart() + "." + parent
	}
	return host
}

func routeSetupReason(r store.CloudflareRecord) string {
	if r.Status == "error" && r.Reason != waitingForTunnel {
		return "Dock couldn't set up its route through the server's Cloudflare tunnel: " + r.Reason
	}
	return "Dock is setting up its route through the server's Cloudflare tunnel"
}

func (c *Core) saveDomainStatus(ctx context.Context, ss svcScope, ing serverIngress, d store.Domain, status apitypes.DomainStatus, reason string, private bool, route *store.CloudflareRecord) {
	changed := string(status) != d.Status
	if changed || reason != d.StatusReason || private != d.Private {
		if err := c.store.UpdateDomainStatus(ctx, store.UpdateDomainStatusParams{Status: string(status), StatusReason: reason, Private: private, ID: d.ID}); err != nil {
			c.log.Error("update domain status", "domain", d.Hostname, "err", err)
			return
		}
		if status == apitypes.DomainActive && ss.env.Preview {

			if pv, err := c.store.GetPreviewByEnvironment(ctx, ss.env.ID); err == nil && pv.ClosedAt == nil {
				c.refreshPreview(pv.ID)
			}
		}
		d.Status, d.StatusReason, d.Private = string(status), reason, private
		if private && status == apitypes.DomainIssuingCertificate {
			c.wakeWildcards()
		}
	}

	siblings, _ := c.store.ListDomainsByService(ctx, d.ServiceID)
	dom := c.toDomain(ss, d, siblings, ing)
	c.withRoute(&dom, route)
	if route == nil {
		if r, err := c.store.GetDNSRecord(ctx, d.Hostname); err == nil {
			c.withDNSRecord(&dom, &r, ing)
		}
	}
	doms := []apitypes.Domain{dom}
	if err := c.withPaths(ctx, Actor{}, ss, doms); err != nil {
		c.log.Error("read a domain's paths", "domain", d.Hostname, "err", err)
	}
	c.publish(ss, apitypes.Event{Type: apitypes.EventDomain, Domain: &doms[0]})
	if changed {
		c.tellReceivers(ctx, ss, d.Hostname)
	}
}

func ipRecordType(ip string) string {
	if strings.Contains(ip, ":") {
		return "AAAA"
	}
	return "A"
}

// reservedBaseLabels are the names directly under a server's base domain
// that an organization can't take for a service or a status page: ones
// Dock uses or may use for itself, and ones browsers, mail servers and
// certificate authorities give a meaning to on any domain. Everything
// under a base domain is trusted as the platform's (needsProof asks no
// TXT record there), so whoever held one of these could pass for the
// platform. Generated hostnames end in a random part (ADR 0087) and never
// match. Operators may still use them: the base domain is theirs.
//
// Checked when a hostname is added or changed (reservedHostErr), never
// for one already held, so nothing that works today stops.
var reservedBaseLabels = map[string]bool{

	"dock": true, "console": true, "registry": true, "api": true, "admin": true,
	"hooks": true, "status": true, "stats": true, "analytics": true,
	"auth": true, "login": true, "sso": true, "git": true, "preview": true, "previews": true,

	"www": true, "localhost": true, "wpad": true, "isatap": true,

	"mail": true, "smtp": true, "imap": true, "pop": true, "mx": true, "mta-sts": true,
	"autoconfig": true, "autodiscover": true,

	"ns": true, "ns1": true, "ns2": true, "_acme-challenge": true, "_dmarc": true, "_domainkey": true, "_mta-sts": true,
}

func (c *Core) reservedBases(ing serverIngress) []string {
	return []string{ing.baseDomain, strings.TrimPrefix(c.cfg.BaseDomain, "*.")}
}

func reservedHostErr(a Actor, host string, bases ...string) error {
	if a.Operator || a.userPlatform == apitypes.PlatformOperator {
		return nil
	}
	label, rest, ok := strings.Cut(host, ".")
	if !ok || !reservedBaseLabels[label] {
		return nil
	}
	for _, base := range bases {
		if base != "" && rest == base {
			return errf(apitypes.CodeHostnameTaken, "%s is reserved for the platform under %s; pick another name, like %s-app.%s", host, base, label, base)
		}
	}
	return nil
}
