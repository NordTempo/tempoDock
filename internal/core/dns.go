package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// DNS connections besides Cloudflare (ADR 2026-12-16-dns-providers):
// credentials for Hetzner, Route 53, DigitalOcean, OVH or Porkbun, with
// which Dock adds A/AAAA records for domains from their zones
// (dns_records.go) and DNS-01 records for wildcard certificates
// (wildcards.go). They are the platform's or an org's own, as Cloudflare
// connections are, and their zones are kept in memory to match
// hostnames. Credentials are sealed with c.box and never returned.

type dnsState struct {
	newProvider func(dnsprovider.Kind, dnsprovider.Credentials) (dnsprovider.Provider, error)

	kick chan struct{}

	mu sync.Mutex

	zones []dnsZone

	pause map[int64]time.Time
}

type dnsZone struct {
	store.DnsZone
	org      int64
	shared   bool
	conn     string
	provider dnsprovider.Kind
}

func (z dnsZone) usableBy(org int64) bool {
	if z.org == 0 {
		return org == 0 || z.shared
	}
	return z.org == org
}

func (z dnsZone) zone() dnsprovider.Zone { return dnsprovider.Zone{ID: z.ZoneID, Name: z.Name} }

func newDNSState(api string, newProvider func(dnsprovider.Kind, dnsprovider.Credentials) (dnsprovider.Provider, error)) dnsState {
	if newProvider == nil {
		newProvider = func(k dnsprovider.Kind, cr dnsprovider.Credentials) (dnsprovider.Provider, error) {
			return dnsprovider.New(k, cr, dnsprovider.Options{API: api})
		}
	}
	return dnsState{newProvider: newProvider, kick: make(chan struct{}, 1), pause: map[int64]time.Time{}}
}

func (c *Core) kickDNS() {
	select {
	case c.dns.kick <- struct{}{}:
	default:
	}
}

func (c *Core) loadDNSZones(ctx context.Context) error {
	rows, err := c.store.ListDNSZones(ctx)
	if err != nil {
		return err
	}
	zones := toDNSZones(rows)
	c.dns.mu.Lock()
	c.dns.zones = zones
	c.dns.mu.Unlock()
	c.kickWildcards()
	return nil
}

func toDNSZones(rows []store.ListDNSZonesRow) []dnsZone {
	zones := make([]dnsZone, len(rows))
	for i, r := range rows {
		zones[i] = dnsZone{DnsZone: r.DnsZone, org: r.OrgID, shared: r.Shared, conn: r.ConnectionName, provider: dnsprovider.Kind(r.Provider)}
	}
	slices.SortStableFunc(zones, func(a, b dnsZone) int { return cmp.Compare(len(b.Name), len(a.Name)) })
	return zones
}

// pickDNSZone is pickZone for DNS zones: the org's own first, else the
// platform's (shared, unless org is 0); zones are longest name first.
func pickDNSZone(zones []dnsZone, org int64, match func(dnsZone) bool) (dnsZone, bool) {
	var platform *dnsZone
	for i, z := range zones {
		if !z.usableBy(org) || !match(z) {
			continue
		}
		if z.org != 0 {
			return z, true
		}
		if platform == nil {
			platform = &zones[i]
		}
	}
	if platform == nil {
		return dnsZone{}, false
	}
	return *platform, true
}

func (c *Core) dnsZoneFor(org int64, hostname string) (dnsZone, bool) {
	c.dns.mu.Lock()
	defer c.dns.mu.Unlock()
	return pickDNSZone(c.dns.zones, org, func(z dnsZone) bool { return inZone(hostname, z.Name) })
}

func (c *Core) usableDNSZones(org int64) []apitypes.DNSZone {
	c.dns.mu.Lock()
	defer c.dns.mu.Unlock()
	var out []apitypes.DNSZone
	for _, z := range c.dns.zones {
		if !z.usableBy(org) || slices.ContainsFunc(out, func(o apitypes.DNSZone) bool { return o.Name == z.Name }) {
			continue
		}
		if z, ok := pickDNSZone(c.dns.zones, org, func(o dnsZone) bool { return o.Name == z.Name }); ok {
			out = append(out, apitypes.DNSZone{Name: z.Name, Provider: string(z.provider), Connection: z.conn, Platform: z.org == 0})
		}
	}
	return out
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
	for _, z := range c.usableDNSZones(a.OrgID) {
		if !slices.ContainsFunc(out, func(o apitypes.DNSZone) bool { return o.Name == z.Name }) {
			out = append(out, z)
		}
	}
	slices.SortFunc(out, func(a, b apitypes.DNSZone) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func dnsAAD(org *int64, name string) secrets.AAD {
	if org == nil {
		return sealedDNSCredentials.AAD(name)
	}
	return sealedDNSCredentials.AAD(strconv.FormatInt(*org, 10) + "/" + name)
}

func dnsOwner(row store.DnsConnection) int64 {
	if row.OrgID == nil {
		return 0
	}
	return *row.OrgID
}

func (c *Core) dnsCredentials(row store.DnsConnection) (dnsprovider.Credentials, error) {
	var cr dnsprovider.Credentials
	raw, err := c.box.Open(row.Credentials, dnsAAD(row.OrgID, row.Name))
	if err != nil {
		return cr, fmt.Errorf("open the credentials of DNS connection %s: %w", row.Name, err)
	}
	return cr, json.Unmarshal(raw, &cr)
}

func (c *Core) dnsProvider(row store.DnsConnection) (dnsprovider.Provider, error) {
	cr, err := c.dnsCredentials(row)
	if err != nil {
		return nil, err
	}
	return c.dns.newProvider(dnsprovider.Kind(row.Provider), cr)
}

func toCredentials(in apitypes.DNSCredentials) dnsprovider.Credentials {
	return dnsprovider.Credentials{
		Token: strings.TrimSpace(in.Token), KeyID: strings.TrimSpace(in.KeyID), Secret: strings.TrimSpace(in.Secret),
		ConsumerKey: strings.TrimSpace(in.ConsumerKey), Endpoint: strings.TrimSpace(in.Endpoint),
	}
}

func dnsSetCommand(row store.DnsConnection) string {
	return "dock dns set " + row.Name + cfFlag(row.OrgID) + " --credentials-stdin"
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
	zones, err := c.checkDNS(ctx, kind, creds)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	sealed, err := c.sealDNS(ref, req.Name, creds)
	if err != nil {
		return apitypes.DNSConnection{}, err
	}
	t := now()
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		row, err := q.CreateDNSConnection(ctx, store.CreateDNSConnectionParams{
			OrgID: ref, Name: req.Name, Provider: string(kind), Shared: req.Shared, Credentials: sealed,
			CreatedAt: t, UpdatedAt: t, UpdatedBy: a.Name,
		})
		if err != nil {
			return err
		}
		_, _, err = saveDNSZones(ctx, q, row.ID, zones)
		return err
	})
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

func (c *Core) sealDNS(org *int64, name string, creds dnsprovider.Credentials) ([]byte, error) {
	raw, err := json.Marshal(creds)
	if err != nil {
		return nil, err
	}
	return c.box.Seal(raw, dnsAAD(org, name))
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
		return apitypes.DNSConnection{}, invalid("give DNS connection %s new credentials (`%s`)", name, dnsSetCommand(row))
	}
	var changed *zoneChange
	if req.Credentials != nil {
		creds := toCredentials(*req.Credentials)
		if creds.Endpoint == "" && dnsprovider.Kind(row.Provider) == dnsprovider.OVH {
			old, err := c.dnsCredentials(row)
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
	creds, err := c.dnsCredentials(row)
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
	zones, err := c.checkDNS(ctx, dnsprovider.Kind(row.Provider), creds)
	if err != nil {
		return zoneChange{}, err
	}
	sealed, err := c.sealDNS(row.OrgID, row.Name, creds)
	if err != nil {
		return zoneChange{}, err
	}
	t := now()
	ch := zoneChange{zones: len(zones)}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.UpdateDNSConnection(ctx, store.UpdateDNSConnectionParams{Credentials: sealed, UpdatedAt: t, UpdatedBy: a.Name, ID: row.ID}); err != nil {
			return err
		}
		if err := q.RetryConnectionDNSRecords(ctx, store.RetryConnectionDNSRecordsParams{UpdatedAt: t, ConnectionID: row.ID}); err != nil {
			return err
		}
		if ch.added, ch.dropped, err = saveDNSZones(ctx, q, row.ID, zones); err != nil {
			return err
		}
		ch.failed, err = c.rehomeDNSRecords(ctx, q, row, false)
		return err
	})
	if err != nil {
		return zoneChange{}, err
	}
	c.connectionWorks(ctx, dnsAlertKey(row.ID))
	c.dnsChanged(ctx)
	return ch, nil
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
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.DeleteDNSZones(ctx, row.ID); err != nil {
			return err
		}
		if _, err := c.rehomeDNSRecords(ctx, q, row, true); err != nil {
			return err
		}
		return q.DeleteDNSConnection(ctx, row.ID)
	})
	if err != nil {
		return err
	}
	c.connectionWorks(ctx, dnsAlertKey(row.ID))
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
	c.kickDNS()
	c.kickWildcards()
	return apitypes.DNSRetried{Retried: n + wildcards}, nil
}

func (c *Core) dnsChanged(ctx context.Context) {
	if err := c.loadDNSZones(ctx); err != nil {
		c.log.Error("load DNS zones", "err", err)
		return
	}
	c.kickDNS()
}

func saveDNSZones(ctx context.Context, q *store.Queries, connID int64, zones []dnsprovider.Zone) (added, dropped []string, err error) {
	held, err := q.ListDNSZones(ctx)
	if err != nil {
		return nil, nil, err
	}
	before := map[string]bool{}
	for _, h := range held {
		if h.DnsZone.ConnectionID == connID {
			before[h.DnsZone.Name] = true
		}
	}
	if err := q.DeleteDNSZones(ctx, connID); err != nil {
		return nil, nil, err
	}
	for _, z := range zones {
		if err := q.SaveDNSZone(ctx, store.SaveDNSZoneParams{ConnectionID: connID, ZoneID: z.ID, Name: z.Name}); err != nil {
			return nil, nil, err
		}
		if !before[z.Name] {
			added = append(added, z.Name)
		}
		delete(before, z.Name)
	}
	for name := range before {
		dropped = append(dropped, name)
	}
	slices.Sort(added)
	slices.Sort(dropped)
	return added, dropped, nil
}

// rehomeDNSRecords moves the records of conn whose zone it no longer
// holds (all of them when removing) to another connection the domain's
// org may use that holds the zone, and fails the rest; it returns the
// hostnames that failed. Removing, the rest go with the connection.
func (c *Core) rehomeDNSRecords(ctx context.Context, q *store.Queries, conn store.DnsConnection, removing bool) ([]string, error) {
	recs, err := q.ListConnectionDNSRecords(ctx, conn.ID)
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	rows, err := q.ListDNSZones(ctx)
	if err != nil {
		return nil, err
	}
	zones := toDNSZones(rows)
	var failed []string
	t := now()
	for _, rr := range recs {
		r, org := rr.DnsRecord, rr.OrgID
		if rr.DnsRecord.DomainID == nil {
			org = dnsOwner(conn)
		}
		if !removing && slices.ContainsFunc(zones, func(z dnsZone) bool { return z.ConnectionID == conn.ID && z.Name == r.ZoneName }) {
			continue
		}
		if z, ok := pickDNSZone(zones, org, func(z dnsZone) bool { return z.ConnectionID != conn.ID && z.Name == r.ZoneName }); ok {
			if err := q.MoveDNSRecord(ctx, store.MoveDNSRecordParams{ConnectionID: z.ConnectionID, ZoneID: z.ZoneID, UpdatedAt: t, ID: r.ID}); err != nil {
				return nil, err
			}
			continue
		}
		if removing {
			continue
		}
		reason := fmt.Sprintf("DNS connection %s no longer reaches the zone %s, and no other connection this domain may use has it; give a connection's credentials that zone, then refresh it (`dock dns refresh <name>`)", conn.Name, r.ZoneName)
		if r.Status == "error" && r.Reason == reason {
			continue
		}
		if err := q.FailDNSRecord(ctx, store.FailDNSRecordParams{Reason: reason, UpdatedAt: t, ID: r.ID}); err != nil {
			return nil, err
		}
		failed = append(failed, r.Hostname)
	}
	return failed, nil
}

// dnsCheckParallel is how many zones checkDNS reads at once: Route 53
// allows an account five requests a second, and Porkbun answers each
// read with the whole zone.
func dnsCheckParallel(kind dnsprovider.Kind) int {
	switch kind {
	case dnsprovider.Route53, dnsprovider.Porkbun:
		return 1
	default:
		return 8
	}
}

// checkDNS signs in with creds, lists the zones and reads one name in
// each, a few at a time; zones it may not read are left out.
func (c *Core) checkDNS(ctx context.Context, kind dnsprovider.Kind, creds dnsprovider.Credentials) ([]dnsprovider.Zone, error) {
	p, err := c.dns.newProvider(kind, creds)
	if err != nil {
		return nil, invalid("%v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, cfCheckTimeout)
	defer cancel()
	zones, err := p.Zones(ctx)
	if err != nil {
		return nil, dnsCheckErr(err, "list zones")
	}
	readable := make([]bool, len(zones))
	errs := make([]error, len(zones))
	sem := make(chan struct{}, dnsCheckParallel(kind))
	var wg sync.WaitGroup
	for i, z := range zones {
		goErr(&wg, c.log, "checking a DNS zone", &errs[i], func() error {
			sem <- struct{}{}
			defer func() { <-sem }()
			_, err := p.Records(ctx, z, "_dock."+z.Name)
			if e, ok := dnsprovider.AsError(err); ok && (e.Denied() || e.Status == 404) {
				return nil
			}
			readable[i] = err == nil
			return err
		})
	}
	wg.Wait()
	var usable []dnsprovider.Zone
	for i, z := range zones {
		if errs[i] != nil {
			return nil, dnsCheckErr(errs[i], "read the records of "+z.Name)
		}
		if readable[i] {
			usable = append(usable, z)
		}
	}
	return usable, nil
}

func dnsCheckErr(err error, what string) error {
	e, ok := dnsprovider.AsError(err)
	switch {
	case !ok:
		return err
	case e.Temporary():
		return errf(apitypes.CodeConflict, "could not %s: %v; try again", what, e)
	case e.Denied():
		return invalid("%s refused the credentials when Dock tried to %s (%s); check that they were copied whole and may read and change DNS", e.Kind.Title(), what, e.Message)
	}
	return invalid("could not %s: %v", what, e)
}

func dnsAlertKey(id int64) string { return "dns:" + strconv.FormatInt(id, 10) }

func (c *Core) dnsFailed(ctx context.Context, conn store.DnsConnection, msg, command string) {
	c.connectionFailedIn(ctx, dnsOwner(conn), dnsAlertKey(conn.ID), "dns:"+conn.Name,
		"DNS connection "+conn.Name+" is failing", msg, command)
}
