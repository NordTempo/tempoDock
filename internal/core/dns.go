package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dnsconn"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// DNS connections besides Cloudflare (ADR 2026-12-16-dns-providers):
// who may add, change and remove them, and their audits. The
// connections, their zones and their records' worker are dnsconn's.

func (c *Core) loadDNSZones(ctx context.Context) error {
	if err := c.dnsConns.Load(ctx); err != nil {
		return err
	}
	c.kickWildcards()
	return nil
}

// ListDNSZones returns every zone the actor's org may add domains from,
// Cloudflare's and other providers', one per name: Cloudflare's when
// both hold it, as `dock domain add --dns` picks. Anyone who can add
// domains may list them.
func (c *Core) ListDNSZones(_ context.Context, a Actor) ([]apitypes.DNSZone, error) {
	if !a.Operator {
		if err := a.require(apitypes.ScopeDeploy, "listing DNS zones"); err != nil {
			return nil, err
		}
	}
	out := []apitypes.DNSZone{}
	for _, z := range c.usableZones(a.OrgID) {
		out = append(out, apitypes.DNSZone{Name: z.Name, Provider: "cloudflare", Connection: z.Connection, Platform: z.Platform})
	}
	for _, z := range c.dnsConns.Usable(a.OrgID) {
		if !slices.ContainsFunc(out, func(o apitypes.DNSZone) bool { return o.Name == z.Name }) {
			out = append(out, z)
		}
	}
	sorted.By(out, func(a, b apitypes.DNSZone) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func toCredentials(in apitypes.DNSCredentials) dnsprovider.Credentials {
	return dnsprovider.Credentials{
		Token: strings.TrimSpace(in.Token), KeyID: strings.TrimSpace(in.KeyID), Secret: strings.TrimSpace(in.Secret),
		ConsumerKey: strings.TrimSpace(in.ConsumerKey), Endpoint: strings.TrimSpace(in.Endpoint),
	}
}

// ListDNS returns the org's DNS connections (with platform, the
// platform's), by name.
func (c *Core) ListDNS(ctx context.Context, a Actor, platform bool) ([]apitypes.DNSConnection, error) {
	org, err := connectionsIn(a, platform, "listing DNS connections")
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListDNSConnectionsOf(ctx, org)
	if err != nil {
		return nil, err
	}
	zones, err := c.store.ListDNSZones(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.DNSConnection, len(rows))
	for i, r := range rows {
		n, err := c.store.CountConnectionDNSRecords(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		out[i] = toDNSConnection(r, zones, n)
	}
	return out, nil
}

func toDNSConnection(r store.DnsConnection, zones []store.ListDNSZonesRow, records int64) apitypes.DNSConnection {
	out := apitypes.DNSConnection{
		Name: r.Name, Provider: apitypes.DNSProvider(r.Provider), Shared: r.Shared, Status: apitypes.CloudflareStatus(r.Status),
		StatusReason: r.StatusReason, Zones: []string{}, Records: records, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy,
	}
	for _, z := range zones {
		if z.DnsZone.ConnectionID == r.ID {
			out.Zones = append(out.Zones, z.DnsZone.Name)
		}
	}
	return out
}

func (c *Core) dnsView(ctx context.Context, org int64, name string) (apitypes.DNSConnection, error) {
	all, err := c.ListDNS(ctx, System.InOrg(org), org == 0)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	for _, d := range all {
		if d.Name == name {
			return d, nil
		}
	}
	return apitypes.DNSConnection{}, notFound("no DNS connection named %s", name)
}

func (c *Core) dnsConnection(ctx context.Context, org int64, name string) (store.DnsConnection, error) {
	row, err := c.store.GetDNSConnection(ctx, store.GetDNSConnectionParams{Org: org, Name: name})
	if store.IsNotFound(err) {
		return row, notFound("no DNS connection named %s; `dock dns%s` lists them", name, cfFlag(orgRef(org)))
	}
	return row, err
}

// AddDNS saves a new DNS connection for the org (with platform, the
// platform) after checking its credentials, and lists the zones domains
// can be added from. Only the platform's may be shared.
func (c *Core) AddDNS(ctx context.Context, a Actor, platform bool, req apitypes.CreateDNSConnectionRequest) (apitypes.DNSConnection, error) {
	org, err := connectionsIn(a, platform, "adding DNS connections")
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	if req.Shared && org != 0 {
		return apitypes.DNSConnection{}, invalid("only the platform's DNS connections are shared; an organization's own serve its domains only")
	}
	if err := validName("DNS connection", req.Name); err != nil {
		return apitypes.DNSConnection{}, err
	}
	kind := req.Provider
	creds := toCredentials(req.Credentials)
	if err := creds.Check(kind); err != nil {
		return apitypes.DNSConnection{}, invalid("%v", err)
	}
	ref := orgRef(org)
	if _, err := c.store.GetDNSConnection(ctx, store.GetDNSConnectionParams{Org: org, Name: req.Name}); err == nil {
		return apitypes.DNSConnection{}, conflict("a DNS connection named %s exists; pick another name, or give it new credentials with `dock dns set %s%s --credentials-stdin`", req.Name, req.Name, cfFlag(ref))
	} else if !store.IsNotFound(err) {
		return apitypes.DNSConnection{}, err
	}
	zones, err := c.dnsConns.Check(ctx, kind, creds)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	sealed, err := c.dnsConns.Seal(ref, req.Name, creds)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	t := now()
	err = c.dnsConns.Create(ctx, store.CreateDNSConnectionParams{
		OrgID: ref, Name: req.Name, Provider: string(kind), Shared: req.Shared, Credentials: sealed,
		CreatedAt: t, UpdatedAt: t, UpdatedBy: a.Name,
	}, zones)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	summary := fmt.Sprintf("added %s connection %s: %d zones", kind.Title(), req.Name, len(zones))
	if req.Shared {
		summary += ", shared with organizations"
	}
	c.audit(ctx, cfAudit(a, org), "dns.connection_add", nil, nil, req.Name, summary)
	c.dnsChanged(ctx)
	return c.dnsView(ctx, org, req.Name)
}

// UpdateDNS gives a DNS connection new credentials, checked like new
// ones, and lists its zones again; and on a platform connection shares
// it or stops sharing it. Records waiting for working credentials resume.
func (c *Core) UpdateDNS(ctx context.Context, a Actor, platform bool, name string, req apitypes.UpdateDNSConnectionRequest) (apitypes.DNSConnection, error) {
	org, err := connectionsIn(a, platform, "changing DNS connections")
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	row, err := c.dnsConnection(ctx, org, name)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	switch {
	case req.Shared != nil && org != 0:
		return apitypes.DNSConnection{}, invalid("only the platform's DNS connections are shared; an organization's own serve its domains only")
	case req.Credentials == nil && req.Shared == nil:
		return apitypes.DNSConnection{}, invalid("give DNS connection %s new credentials (`%s`)", name, dnsconn.SetCommand(row))
	}
	var changed *zoneChange
	if req.Credentials != nil {
		creds := toCredentials(*req.Credentials)
		if creds.Endpoint == "" && dnsprovider.Kind(row.Provider) == dnsprovider.OVH {
			old, err := c.dnsConns.Credentials(row)
			if err != nil {
				return apitypes.DNSConnection{}, err
			}
			creds.Endpoint = old.Endpoint
		}
		if err := creds.Check(dnsprovider.Kind(row.Provider)); err != nil {
			return apitypes.DNSConnection{}, invalid("%v", err)
		}
		ch, err := c.recheckDNS(ctx, a, row, creds)
		if err != nil {
			return apitypes.DNSConnection{}, err
		}
		c.audit(ctx, cfAudit(a, org), "dns.connection_update", nil, nil, name, "gave DNS connection "+name+" new credentials"+ch.summary())
		changed = &ch
	}
	if req.Shared != nil && *req.Shared != row.Shared {
		if err := c.store.SetDNSConnectionShared(ctx, store.SetDNSConnectionSharedParams{Shared: *req.Shared, UpdatedAt: now(), UpdatedBy: a.Name, ID: row.ID}); err != nil {
			return apitypes.DNSConnection{}, err
		}
		summary := "shared DNS connection " + name + " with organizations: their domains may use its zones"
		if !*req.Shared {
			summary = "stopped sharing DNS connection " + name + " with organizations; their domains in its zones keep their records"
		}
		c.audit(ctx, a.platform(), "dns.connection_share", nil, nil, name, summary)
		c.dnsChanged(ctx)
	}
	out, err := c.dnsView(ctx, org, name)
	changed.intoDNS(&out)
	return out, err
}

func (ch *zoneChange) intoDNS(d *apitypes.DNSConnection) {
	if ch == nil {
		return
	}
	d.ZonesAdded, d.ZonesDropped, d.DomainsFailed = ch.added, ch.dropped, ch.failed
}

// RefreshDNS checks one of the org's DNS connections (with platform, the
// platform's) again and lists its zones again.
func (c *Core) RefreshDNS(ctx context.Context, a Actor, platform bool, name string) (apitypes.DNSConnection, error) {
	org, err := connectionsIn(a, platform, "refreshing DNS connections")
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	row, err := c.dnsConnection(ctx, org, name)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	creds, err := c.dnsConns.Credentials(row)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	ch, err := c.recheckDNS(ctx, a, row, creds)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	if len(ch.added)+len(ch.dropped) > 0 {
		c.audit(ctx, cfAudit(a, org), "dns.connection_refresh", nil, nil, name, "refreshed DNS connection "+name+ch.summary())
	}
	out, err := c.dnsView(ctx, org, name)
	ch.intoDNS(&out)
	return out, err
}

func (c *Core) recheckDNS(ctx context.Context, a Actor, row store.DnsConnection, creds dnsprovider.Credentials) (zoneChange, error) {
	ch, err := c.dnsConns.Recheck(ctx, row, creds, a.Name)
	if err != nil {
		return zoneChange{}, err
	}
	c.dnsChanged(ctx)
	return zoneChange{zones: ch.Zones, added: ch.Added, dropped: ch.Dropped, failed: ch.Failed}, nil
}

// RemoveDNS deletes one of the org's DNS connections (with platform, the
// platform's). Its domains' records move to another connection that
// holds their zone; Dock forgets the rest, whose values stay in the
// provider.
func (c *Core) RemoveDNS(ctx context.Context, a Actor, platform bool, name string) error {
	org, err := connectionsIn(a, platform, "removing DNS connections")
	if err != nil {
		return err
	}
	row, err := c.dnsConnection(ctx, org, name)
	if err != nil {
		return err
	}
	if err := c.dnsConns.Remove(ctx, row); err != nil {
		return err
	}
	c.audit(ctx, cfAudit(a, org), "dns.connection_remove", nil, nil, name,
		"removed DNS connection "+name+"; its domains moved to another connection with their zone, or their records stay in "+dnsprovider.Kind(row.Provider).Title())
	c.dnsChanged(ctx)
	return nil
}

// RetryDNS works on every failed record again, the platform's and every
// org's, for operators after fixing a permission.
func (c *Core) RetryDNS(ctx context.Context, a Actor) (apitypes.DNSRetried, error) {
	if err := a.requirePlatform(PlatformSettings, "retrying DNS records"); err != nil {
		return apitypes.DNSRetried{}, err
	}
	t := now()
	n, err := c.store.RetryFailedDNSRecords(ctx, t)
	if err != nil {
		return apitypes.DNSRetried{}, err
	}
	wildcards, err := c.store.RetryFailedWildcards(ctx, &t)
	if err != nil {
		return apitypes.DNSRetried{}, err
	}
	hosts, err := c.store.RetryFailedDomainCertificates(ctx, &t)
	if err != nil {
		return apitypes.DNSRetried{}, err
	}
	c.dnsConns.Kick()
	c.kickWildcards()
	return apitypes.DNSRetried{Retried: n + wildcards + hosts}, nil
}

func (c *Core) dnsChanged(ctx context.Context) {
	if err := c.loadDNSZones(ctx); err != nil {
		c.log.Error("load DNS zones", "err", err)
		return
	}
	c.dnsConns.Kick()
}

// Domains from a DNS provider's zone (ADR 2026-12-16-dns-providers): an
// A record per IPv4 and an AAAA per IPv6 address of the domain's server,
// which dnsconn's worker keeps at the provider.

const dnsNameCheckTimeout = 15 * time.Second

// prepareDNSDomain checks that host, in zone z, can point at srv: the
// server takes traffic on public addresses, the connection works, and
// no record Dock didn't add points host elsewhere.
func (c *Core) prepareDNSDomain(ctx context.Context, srv store.Server, z dnsconn.Zone, host string) error {
	title := z.Provider.Title()
	if _, wild := wildcardParent(host); wild {
		return invalid("wildcard domains need a Cloudflare zone; %s is at %s, so add single hostnames under it", z.Name, title)
	}
	ing := c.ingressOf(srv)
	if ing.mode != apitypes.IngressDirect || len(ing.publicIPs) == 0 {
		return invalid("domains from %s point at the server's public addresses, and server %s has none (it takes traffic through a tunnel); add the domain as your own hostname, or from a Cloudflare zone", title, srv.Name)
	}
	conn, err := c.store.GetDNSConnectionByID(ctx, z.ConnectionID)
	if err != nil {
		return err
	}
	if conn.Status != string(apitypes.CloudflareOK) {
		return invalid("DNS connection %s doesn't work (%s); give it new credentials with `%s`", conn.Name, conn.StatusReason, dnsconn.SetCommand(conn))
	}
	p, err := c.dnsConns.Provider(conn)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, dnsNameCheckTimeout)
	defer cancel()
	existing, err := p.Records(cctx, z.Ref(), host)
	if err != nil {
		return dnsconn.CheckErr(err, "look up "+host+" at "+title)
	}
	if inWay := recordsInWay(existing, ing.publicIPs); len(inWay) > 0 {
		return errf(apitypes.CodeHostnameTaken, "%s already has %s at %s that Dock didn't make; pick another name, or remove it there", host, strings.Join(inWay, " and "), title)
	}
	return nil
}

// recordsInWay describes the A, AAAA and CNAME values at a name that
// aren't one of ips.
func recordsInWay(existing []dnsprovider.Record, ips []string) []string {
	var out []string
	for _, r := range existing {
		if r.Type != "A" && r.Type != "AAAA" && r.Type != "CNAME" {
			continue
		}
		for _, v := range r.Values {
			if r.Type == "CNAME" || !slices.ContainsFunc(ips, func(ip string) bool { return dnsprovider.Same(r.Type, ip, v) }) {
				out = append(out, fmt.Sprintf("a %s record to %s", r.Type, v))
			}
		}
	}
	return out
}

// managedZone is the connected zone a hostname added with --dns comes
// from: the longest zone name of either kind, Cloudflare's on a tie.
func (c *Core) managedZone(org int64, host string) (*store.CloudflareZone, *dnsconn.Zone) {
	cf, cfOK := c.zoneFor(org, host)
	dz, dnsOK := c.dnsConns.ZoneFor(org, host)
	switch {
	case cfOK && (!dnsOK || len(cf.Name) >= len(dz.Name)):
		return &cf, nil
	case dnsOK:
		return nil, &dz
	}
	return nil, nil
}

func (c *Core) dnsZoneForDomain(ctx context.Context, ss svcScope, host string) (*dnsconn.Zone, error) {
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
	org := ss.project.OrgID
	if atOrUnderBase(host, c.ingressOf(srv).baseDomain) {
		org = 0
	}
	z, ok := c.dnsConns.ZoneFor(org, host)
	if !ok {
		return nil, invalid("%s isn't in a zone this organization may use", host)
	}
	if err := c.prepareDNSDomain(ctx, srv, z, host); err != nil {
		return nil, err
	}
	return &z, nil
}

func (c *Core) noManagedZone(org int64, host string) error {
	var names []string
	for _, z := range c.usableZones(org) {
		names = append(names, z.Name)
	}
	for _, z := range c.dnsConns.Usable(org) {
		names = append(names, z.Name)
	}
	if len(names) == 0 {
		return invalid("no DNS zone is connected for this organization; its admins add a connection with `dock dns add` or `dock cloudflare add`, or the platform's operator shares one")
	}
	slices.Sort(names)
	return invalid("%s isn't in a connected zone this organization may use (%s)", host, strings.Join(slices.Compact(names), ", "))
}

func dnsRecordStatus(r store.DnsRecord) apitypes.DNSRecordStatus {
	switch {
	case r.Want == cfAbsent:
		return apitypes.DNSDeleting
	case r.Status == "ok":
		return apitypes.DNSReady
	}
	return apitypes.DNSRecordStatus(r.Status)
}

// withDNSRecord sets a domain's DNS from its row in dns_records: the
// provider's progress, and the records it points at the server.
func (c *Core) withDNSRecord(dom *apitypes.Domain, r *store.DnsRecord, ing serverIngress) {
	if r == nil || r.Want == cfAbsent {
		return
	}
	z, _ := c.dnsConns.ZoneByID(r.ConnectionID, r.ZoneName)
	dom.DNS = &apitypes.DomainDNS{Connection: z.Connection, Zone: r.ZoneName, Status: dnsRecordStatus(*r), Reason: r.Reason, Provider: string(z.Provider)}
	dom.DNSRecords = []apitypes.DNSRecord{}
	for _, ip := range ing.publicIPs {
		dom.DNSRecords = append(dom.DNSRecords, apitypes.DNSRecord{Type: dnsconn.AddrType(ip), Name: dom.Hostname, Value: ip})
	}
}

// dnsHost is core as dnsconn.Host.
type dnsHost struct{ c *Core }

var _ dnsconn.Host = dnsHost{}

func (h dnsHost) PublicIPs(srv store.Server) []string {
	ing := h.c.ingressOf(srv)
	if ing.mode != apitypes.IngressDirect {
		return nil
	}
	return ing.publicIPs
}

func (h dnsHost) ConnectionWorks(ctx context.Context, key string) { h.c.connectionWorks(ctx, key) }

func (h dnsHost) ConnectionFailing(ctx context.Context, org int64, key, conn, title, msg, command string) {
	h.c.connectionFailedIn(ctx, org, key, conn, title, msg, command)
}

func (h dnsHost) RouteReady(hostname string) { h.c.routeReady(hostname) }

func (h dnsHost) RecordChanged(ctx context.Context, hostname string) {
	h.c.publishRecord(ctx, hostname)
}
