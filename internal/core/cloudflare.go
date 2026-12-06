package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cloudflare"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Cloudflare (ADR 0036): named connections, each an API token, with which
// Dock runs a Cloudflare tunnel for tunnel servers and routes domains
// added from the token's zones through them (cloudflare_domains.go).
// Dock never points DNS at an IP. Tokens are sealed with c.box and never
// returned.
//
// A connection is the platform's or an org's own (ADR 0062). Operators
// manage the platform's: they run server tunnels and serve Dock's own
// address, and a shared one's zones are open to every org's domains. An
// org's unlimited admins manage its own, whose zones only its domains
// use. A zone may be on several connections, the platform's and any
// number of orgs' (pickZone decides which one a hostname uses); a
// hostname is still routed by one of them only (cloudflare_records).
//
// What Dock wants in Cloudflare is rows in cloudflare_tunnels and
// cloudflare_records; a worker (cloudflare_queue.go) makes Cloudflare
// match, so nothing waits on Cloudflare and a failure is retried. Records
// Dock makes carry the comment dock:<install ID>; Dock only ever edits or
// deletes those.

const (
	cfCheckTimeout = 60 * time.Second

	cfCheckParallel = 8
)

type cfState struct {
	api string

	kick chan struct{}

	mu sync.Mutex

	zones []cfZone

	conns map[int64]string

	tunnels map[int64]string

	pauseUntil time.Time

	redirectsMu sync.Mutex
}

type cfZone struct {
	store.CloudflareZone

	org int64

	shared bool
}

func (z cfZone) usableBy(org int64) bool {
	if z.org == 0 {
		return org == 0 || z.shared
	}
	return z.org == org
}

func newCFState(api string) cfState {
	return cfState{api: api, kick: make(chan struct{}, 1), tunnels: map[int64]string{}}
}

func (c *Core) kickCloudflare() {
	select {
	case c.cf.kick <- struct{}{}:
	default:
	}
}

func (c *Core) loadCloudflare(ctx context.Context) error {
	if err := c.loadCloudflareZones(ctx); err != nil {
		return err
	}
	rows, err := c.store.ListCloudflareTunnels(ctx)
	if err != nil {
		return err
	}
	c.cf.mu.Lock()
	defer c.cf.mu.Unlock()
	for _, r := range rows {
		t := r.CloudflareTunnel
		if t.ServerID != nil && t.TunnelID != "" && t.Want == cfPresent {
			c.cf.tunnels[*t.ServerID] = cloudflare.Tunnel{ID: t.TunnelID}.Hostname()
		}
	}
	return nil
}

func (c *Core) loadCloudflareZones(ctx context.Context) error {
	rows, err := c.store.ListCloudflareZones(ctx)
	if err != nil {
		return err
	}
	zones := toZones(rows)
	conns, err := c.store.ListCloudflareConnections(ctx)
	if err != nil {
		return err
	}
	names := make(map[int64]string, len(conns))
	for _, r := range conns {
		names[r.ID] = r.Name
	}
	c.cf.mu.Lock()
	c.cf.zones, c.cf.conns = zones, names
	c.cf.mu.Unlock()
	// A zone or token may now allow a base domain's wildcard (ADR 0090).
	c.kickWildcards()
	return nil
}

func toZones(rows []store.ListCloudflareZonesRow) []cfZone {
	zones := make([]cfZone, len(rows))
	for i, r := range rows {
		zones[i] = cfZone{CloudflareZone: r.CloudflareZone, org: r.OrgID, shared: r.Shared}
	}
	slices.SortStableFunc(zones, func(a, b cfZone) int { return cmp.Compare(len(b.Name), len(a.Name)) })
	return zones
}

func pickZone(zones []cfZone, org int64, match func(cfZone) bool) (cfZone, bool) {
	var platform *cfZone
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
		return cfZone{}, false
	}
	return *platform, true
}

func inZone(hostname, zone string) bool {
	return hostname == zone || strings.HasSuffix(hostname, "."+zone)
}

func (c *Core) connectionName(id int64) string {
	c.cf.mu.Lock()
	defer c.cf.mu.Unlock()
	return c.cf.conns[id]
}

func (c *Core) zoneFor(org int64, hostname string) (store.CloudflareZone, bool) {
	c.cf.mu.Lock()
	defer c.cf.mu.Unlock()
	z, ok := pickZone(c.cf.zones, org, func(z cfZone) bool { return inZone(hostname, z.Name) })
	return z.CloudflareZone, ok
}

func (c *Core) holdsZone(connID int64, zoneID string) bool {
	c.cf.mu.Lock()
	defer c.cf.mu.Unlock()
	return slices.ContainsFunc(c.cf.zones, func(z cfZone) bool { return z.ConnectionID == connID && z.ZoneID == zoneID })
}

func (c *Core) zoneName(id string) string {
	c.cf.mu.Lock()
	defer c.cf.mu.Unlock()
	for _, z := range c.cf.zones {
		if z.ZoneID == id {
			return z.Name
		}
	}
	return ""
}

func (c *Core) managedTunnel(serverID int64) string {
	c.cf.mu.Lock()
	defer c.cf.mu.Unlock()
	return c.cf.tunnels[serverID]
}

func (c *Core) setManagedTunnel(serverID int64, hostname string) {
	c.cf.mu.Lock()
	defer c.cf.mu.Unlock()
	if hostname == "" {
		delete(c.cf.tunnels, serverID)
		return
	}
	c.cf.tunnels[serverID] = hostname
}

func (c *Core) recordComment() string { return "dock:" + c.install }

func cloudflareAAD(org *int64, name string) secrets.AAD {
	if org == nil {
		return sealedCloudflareToken.AAD(name)
	}
	return sealedCloudflareToken.AAD(strconv.FormatInt(*org, 10) + "/" + name)
}

func (c *Core) cfClient(conn store.CloudflareConnection) (*cloudflare.Client, error) {
	token, err := c.box.Open(conn.Token, cloudflareAAD(conn.OrgID, conn.Name))
	if err != nil {
		return nil, fmt.Errorf("open the token of Cloudflare connection %s: %w", conn.Name, err)
	}
	return &cloudflare.Client{API: c.cf.api, Token: string(token)}, nil
}

func connectionsIn(a Actor, platform bool, action string) (int64, error) {
	if platform {
		return 0, a.requirePlatform(viewing(action, PlatformSettings), action)
	}
	return a.OrgID, a.requireUnlimited(apitypes.ScopeAdmin, action)
}

func cfAudit(a Actor, org int64) Actor {
	if org == 0 {
		return a.platform()
	}
	return a
}

func cfFlag(org *int64) string {
	if org == nil {
		return " --platform"
	}
	return ""
}

// ListCloudflare returns the org's Cloudflare connections (with platform,
// the platform's), by name.
func (c *Core) ListCloudflare(ctx context.Context, a Actor, platform bool) ([]apitypes.Cloudflare, error) {
	org, err := connectionsIn(a, platform, "listing Cloudflare connections")
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListCloudflareConnectionsOf(ctx, org)
	if err != nil {
		return nil, err
	}
	zones, err := c.store.ListCloudflareZones(ctx)
	if err != nil {
		return nil, err
	}
	var tunnels []store.ListCloudflareTunnelsRow
	if org == 0 {
		if tunnels, err = c.store.ListCloudflareTunnels(ctx); err != nil {
			return nil, err
		}
	}
	out := make([]apitypes.Cloudflare, len(rows))
	for i, r := range rows {
		out[i] = toCloudflare(r, zones, tunnels)
	}
	return out, nil
}

func (c *Core) cloudflareView(ctx context.Context, org int64, name string) (apitypes.Cloudflare, error) {
	all, err := c.ListCloudflare(ctx, System.InOrg(org), org == 0)
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	for _, cf := range all {
		if cf.Name == name {
			return cf, nil
		}
	}
	return apitypes.Cloudflare{}, notFound("no Cloudflare connection named %s", name)
}

// AddCloudflare saves a new connection for the org (with platform, the
// platform) after checking its token, and lists the zones domains can be
// added from. Only the platform's may be shared.
func (c *Core) AddCloudflare(ctx context.Context, a Actor, platform bool, req apitypes.CreateCloudflareRequest) (apitypes.Cloudflare, error) {
	org, err := connectionsIn(a, platform, "adding Cloudflare connections")
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	if req.Shared && org != 0 {
		return apitypes.Cloudflare{}, invalid("only the platform's Cloudflare connections are shared; an organization's own serve its domains only")
	}
	if err := validName("Cloudflare connection", req.Name); err != nil {
		return apitypes.Cloudflare{}, err
	}
	ref := orgRef(org)
	if _, err := c.store.GetCloudflareConnection(ctx, store.GetCloudflareConnectionParams{Org: org, Name: req.Name}); err == nil {
		return apitypes.Cloudflare{}, conflict("a Cloudflare connection named %s exists; pick another name, or give it a new token with `dock cloudflare set %s%s --token-stdin`", req.Name, req.Name, cfFlag(ref))
	} else if !store.IsNotFound(err) {
		return apitypes.Cloudflare{}, err
	}
	token := strings.TrimSpace(req.Token)
	account, zones, err := c.checkCloudflare(ctx, token, strings.TrimSpace(req.AccountID))
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	zones = zonesFor(org, zones)
	sealed, err := c.box.Seal([]byte(token), cloudflareAAD(ref, req.Name))
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	t := now()
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		row, err := q.CreateCloudflareConnection(ctx, store.CreateCloudflareConnectionParams{
			OrgID: ref, Name: req.Name, Shared: req.Shared, AccountID: account.ID, AccountName: account.Name, Token: sealed,
			CreatedAt: t, UpdatedAt: t, UpdatedBy: a.Name,
		})
		if err != nil {
			return err
		}
		if _, _, err := saveZones(ctx, q, row, zones); err != nil {
			return err
		}
		_, err = c.rehomeRecords(ctx, q, 0)
		return err
	})
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	summary := fmt.Sprintf("added Cloudflare connection %s: account %s, %d zones", req.Name, account.Name, len(zones))
	if req.Shared {
		summary += ", shared with organizations"
	}
	c.audit(ctx, cfAudit(a, org), "cloudflare.connection_add", nil, nil, req.Name, summary)
	c.cloudflareChanged(ctx)
	return c.cloudflareView(ctx, org, req.Name)
}

func zonesFor(org int64, zones []cloudflare.Zone) []cloudflare.Zone {
	if org == 0 {
		return zones
	}
	return slices.DeleteFunc(zones, func(z cloudflare.Zone) bool { return z.Status != "active" })
}

// UpdateCloudflare gives a connection a new token, checked like a new
// one, and lists its zones again: a connection whose token Cloudflare
// refused works again, and what waited for it resumes. A platform
// connection may be shared or stop being shared, with or without a new
// token; domains that use its zones already keep them, and domains that
// failed when their connection lost a zone it has move to it.
func (c *Core) UpdateCloudflare(ctx context.Context, a Actor, platform bool, name string, req apitypes.UpdateCloudflareRequest) (apitypes.Cloudflare, error) {
	org, err := connectionsIn(a, platform, "changing Cloudflare connections")
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	row, err := c.cloudflareConnection(ctx, org, name)
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	token := strings.TrimSpace(req.Token)
	var changed *zoneChange
	switch {
	case req.Shared != nil && org != 0:
		return apitypes.Cloudflare{}, invalid("only the platform's Cloudflare connections are shared; an organization's own serve its domains only")
	case token == "" && req.AccountID != nil:
		return apitypes.Cloudflare{}, invalid("moving Cloudflare connection %s to another account needs its token too", name)
	case token == "" && req.Shared == nil:
		return apitypes.Cloudflare{}, invalid("give Cloudflare connection %s a new token (`dock cloudflare set %s%s --token-stdin`)", name, name, cfFlag(row.OrgID))
	}
	if token != "" {
		accountID := row.AccountID
		patch(&accountID, req.AccountID)
		if accountID != row.AccountID {
			used, err := c.store.CountConnectionUse(ctx, row.ID)
			if err != nil {
				return apitypes.Cloudflare{}, err
			}
			if used > 0 {
				return apitypes.Cloudflare{}, conflict("Cloudflare connection %s runs tunnels in account %s; it can't move to another account while it does", name, row.AccountName)
			}
		}
		ch, err := c.recheckCloudflare(ctx, a, row, token, accountID)
		if err != nil {
			return apitypes.Cloudflare{}, err
		}
		c.audit(ctx, cfAudit(a, org), "cloudflare.connection_update", nil, nil, name, "gave Cloudflare connection "+name+" a new token"+ch.summary())
		changed = &ch
	}
	if req.Shared != nil && *req.Shared != row.Shared {
		err := c.store.Tx(ctx, func(q *store.Queries) error {
			if err := q.SetCloudflareConnectionShared(ctx, store.SetCloudflareConnectionSharedParams{
				Shared: *req.Shared, UpdatedAt: now(), UpdatedBy: a.Name, ID: row.ID,
			}); err != nil {
				return err
			}
			_, err := c.rehomeRecords(ctx, q, 0)
			return err
		})
		if err != nil {
			return apitypes.Cloudflare{}, err
		}
		summary := "shared Cloudflare connection " + name + " with organizations: their domains may use its zones"
		if !*req.Shared {
			summary = "stopped sharing Cloudflare connection " + name + " with organizations; their domains in its zones keep working"
		}
		c.audit(ctx, a.platform(), "cloudflare.connection_share", nil, nil, name, summary)
		c.cloudflareChanged(ctx)
	}
	out, err := c.cloudflareView(ctx, org, name)
	changed.into(&out)
	return out, err
}

// RefreshCloudflare checks one of the org's connections (with platform,
// the platform's) again and lists its zones again, after zones were
// added to (or taken from) the token in Cloudflare.
func (c *Core) RefreshCloudflare(ctx context.Context, a Actor, platform bool, name string) (apitypes.Cloudflare, error) {
	org, err := connectionsIn(a, platform, "refreshing Cloudflare connections")
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	row, err := c.cloudflareConnection(ctx, org, name)
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	cl, err := c.cfClient(row)
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	ch, err := c.recheckCloudflare(ctx, a, row, cl.Token, row.AccountID)
	if err != nil {
		return apitypes.Cloudflare{}, err
	}
	if len(ch.added)+len(ch.dropped) > 0 {
		c.audit(ctx, cfAudit(a, org), "cloudflare.connection_refresh", nil, nil, name, "refreshed Cloudflare connection "+name+ch.summary())
	}
	out, err := c.cloudflareView(ctx, org, name)
	ch.into(&out)
	return out, err
}

type zoneChange struct {
	zones          int
	added, dropped []string

	failed []string
}

func (ch zoneChange) summary() string {
	s := fmt.Sprintf(": %d zones", ch.zones)
	if len(ch.added) > 0 {
		s += ", added " + strings.Join(ch.added, ", ")
	}
	if len(ch.dropped) > 0 {
		s += ", dropped " + strings.Join(ch.dropped, ", ")
	}
	if len(ch.failed) > 0 {
		s += fmt.Sprintf("; %d domains in them no longer route (%s)", len(ch.failed), strings.Join(ch.failed, ", "))
	}
	return s
}

func (ch *zoneChange) into(cf *apitypes.Cloudflare) {
	if ch == nil {
		return
	}
	cf.ZonesAdded, cf.ZonesDropped, cf.DomainsFailed = ch.added, ch.dropped, ch.failed
}

func (c *Core) recheckCloudflare(ctx context.Context, a Actor, row store.CloudflareConnection, token, accountID string) (zoneChange, error) {
	account, zones, err := c.checkCloudflare(ctx, token, accountID)
	if err != nil {
		return zoneChange{}, err
	}
	zones = zonesFor(cfOwner(row), zones)
	sealed, err := c.box.Seal([]byte(token), cloudflareAAD(row.OrgID, row.Name))
	if err != nil {
		return zoneChange{}, err
	}
	t := now()
	ch := zoneChange{zones: len(zones)}
	var stranded []int64
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if _, err := q.UpdateCloudflareConnection(ctx, store.UpdateCloudflareConnectionParams{
			AccountID: account.ID, AccountName: account.Name, Token: sealed, UpdatedAt: t, UpdatedBy: a.Name, ID: row.ID,
		}); err != nil {
			return err
		}
		if err := q.RetryConnectionRecords(ctx, store.RetryConnectionRecordsParams{UpdatedAt: t, ConnectionID: row.ID}); err != nil {
			return err
		}
		if err := q.RetryConnectionRedirects(ctx, store.RetryConnectionRedirectsParams{UpdatedAt: t, ConnectionID: row.ID}); err != nil {
			return err
		}
		if ch.added, ch.dropped, err = saveZones(ctx, q, row, zones); err != nil {
			return err
		}

		if stranded, err = q.FailStrandedCloudflareRedirects(ctx, store.FailStrandedCloudflareRedirectsParams{
			Reason: strandedRedirectReason(row.Name), UpdatedAt: t, Connection: row.ID,
		}); err != nil {
			return err
		}
		ch.failed, err = c.rehomeRecords(ctx, q, row.ID)
		return err
	})
	if err != nil {
		return zoneChange{}, err
	}
	for _, id := range stranded {
		c.publishRedirect(ctx, id)
	}
	c.connectionWorks(ctx, cloudflareAlertKey(row.ID))
	c.cloudflareChanged(ctx)
	c.publishRecords(ctx, ch.failed)
	return ch, nil
}

// RemoveCloudflare deletes one of the org's connections (with platform,
// the platform's) that no tunnel uses. Its domains move to another
// connection that holds their zone (rehomeRecords); Dock forgets the
// rest, whose records stay in Cloudflare. A connection with redirects is
// refused, naming them, unless force: then they are deleted in
// Cloudflare first (dropRedirects).
func (c *Core) RemoveCloudflare(ctx context.Context, a Actor, platform bool, name string, force bool) error {
	org, err := connectionsIn(a, platform, "removing Cloudflare connections")
	if err != nil {
		return err
	}
	row, err := c.cloudflareConnection(ctx, org, name)
	if err != nil {
		return err
	}
	used, err := c.store.CountConnectionUse(ctx, row.ID)
	if err != nil {
		return err
	}
	if used > 0 {
		return conflict("Cloudflare connection %s runs server tunnels, so it can't be removed; to take zones off it, give it a token that reaches only the zones it should keep (`dock cloudflare set %s%s --token-stdin`)", name, name, cfFlag(row.OrgID))
	}
	redirects, err := c.store.ListConnectionRedirects(ctx, row.ID)
	if err != nil {
		return err
	}
	var left []string
	if len(redirects) > 0 {
		if !force {
			return conflict("Cloudflare connection %s has %s; remove them first, or remove the connection with them (`dock cloudflare remove %s%s --force`)",
				name, describeRedirects(redirects), name, cfFlag(row.OrgID))
		}
		if err := c.store.SetConnectionRedirectsAbsent(ctx, store.SetConnectionRedirectsAbsentParams{UpdatedAt: now(), UpdatedBy: a.Name, ConnectionID: row.ID}); err != nil {
			return err
		}
		if left, err = c.dropRedirects(ctx, row, redirects); err != nil {
			c.kickCloudflare()
			return err
		}
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if err := q.DeleteCloudflareZones(ctx, row.ID); err != nil {
			return err
		}
		if _, err := c.rehomeRecords(ctx, q, row.ID); err != nil {
			return err
		}
		return q.DeleteCloudflareConnection(ctx, row.ID)
	})
	if err != nil {
		return err
	}
	c.connectionWorks(ctx, cloudflareAlertKey(row.ID))
	summary := "removed Cloudflare connection " + name + "; its domains moved to another connection with their zone, or their records stay in Cloudflare"
	if len(redirects) > 0 {
		summary += fmt.Sprintf("; removed its %d redirects", len(redirects))
		if len(left) > 0 {
			summary += " (their rules stay in Cloudflare for " + strings.Join(left, ", ") + ")"
		}
	}
	c.audit(ctx, cfAudit(a, org), "cloudflare.connection_remove", nil, nil, name, summary)
	c.cloudflareChanged(ctx)
	return nil
}

func (c *Core) cloudflareChanged(ctx context.Context) {
	if err := c.loadCloudflareZones(ctx); err != nil {
		c.log.Error("load Cloudflare zones", "err", err)
		return
	}
	c.kickCloudflare()
}

func (c *Core) cloudflareConnection(ctx context.Context, org int64, name string) (store.CloudflareConnection, error) {
	row, err := c.store.GetCloudflareConnection(ctx, store.GetCloudflareConnectionParams{Org: org, Name: name})
	if store.IsNotFound(err) {
		return row, notFound("no Cloudflare connection named %s; `dock cloudflare%s` lists them", name, cfFlag(orgRef(org)))
	}
	return row, err
}

func cfOwner(row store.CloudflareConnection) int64 {
	if row.OrgID == nil {
		return 0
	}
	return *row.OrgID
}

func (c *Core) pickCloudflare(ctx context.Context, name string) (store.CloudflareConnection, error) {
	if name != "" {
		row, err := c.cloudflareConnection(ctx, 0, name)
		if err == nil && row.Status != string(apitypes.CloudflareOK) {
			err = invalid("Cloudflare connection %s doesn't work (%s); give it a new token with `dock cloudflare set %s --platform --token-stdin`", name, row.StatusReason, name)
		}
		return row, err
	}
	rows, err := c.store.ListCloudflareConnectionsOf(ctx, 0)
	if err != nil {
		return store.CloudflareConnection{}, err
	}
	switch len(rows) {
	case 0:
		return store.CloudflareConnection{}, invalid("the platform has no Cloudflare connection yet; add one with `dock cloudflare add <name> --platform --token-stdin`")
	case 1:
		return c.pickCloudflare(ctx, rows[0].Name)
	}
	names := make([]string, len(rows))
	for i, r := range rows {
		names[i] = r.Name
	}
	return store.CloudflareConnection{}, invalid("the platform has several Cloudflare connections (%s); name one with --cloudflare", strings.Join(names, ", "))
}

func saveZones(ctx context.Context, q *store.Queries, conn store.CloudflareConnection, zones []cloudflare.Zone) (added, dropped []string, err error) {
	held, err := q.ListCloudflareZones(ctx)
	if err != nil {
		return nil, nil, err
	}
	before := map[string]bool{}
	for _, h := range held {
		if h.CloudflareZone.ConnectionID == conn.ID {
			before[h.CloudflareZone.Name] = true
		}
	}
	if err := q.DeleteCloudflareZones(ctx, conn.ID); err != nil {
		return nil, nil, err
	}
	for _, z := range zones {
		name := strings.ToLower(z.Name)
		if err := q.SaveCloudflareZone(ctx, store.SaveCloudflareZoneParams{ConnectionID: conn.ID, ZoneID: z.ID, Name: name}); err != nil {
			return nil, nil, err
		}
		if !before[name] {
			added = append(added, name)
		}
		delete(before, name)
	}
	for name := range before {
		dropped = append(dropped, name)
	}
	slices.Sort(added)
	slices.Sort(dropped)
	return added, dropped, nil
}

func (c *Core) rehomeRecords(ctx context.Context, q *store.Queries, from int64) ([]string, error) {
	stranded, err := q.ListStrandedCloudflareRecords(ctx)
	if err != nil || len(stranded) == 0 {
		return nil, err
	}
	rows, err := q.ListCloudflareZones(ctx)
	if err != nil {
		return nil, err
	}
	zones := toZones(rows)
	servers, err := q.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	base := make(map[int64]string, len(servers))
	for _, srv := range servers {
		base[srv.ID] = c.ingressOf(srv).baseDomain
	}
	var failed []string
	t := now()
	for _, s := range stranded {
		r, org := s.CloudflareRecord, s.OrgID
		if r.ServerID != nil && atOrUnderBase(r.Hostname, base[*r.ServerID]) {
			org = 0
		}
		if z, ok := pickZone(zones, org, func(z cfZone) bool { return z.ZoneID == r.ZoneID }); ok {
			if err := q.MoveCloudflareRecord(ctx, store.MoveCloudflareRecordParams{ConnectionID: z.ConnectionID, UpdatedAt: t, ID: r.ID}); err != nil {
				return nil, err
			}
			continue
		}
		reason := strandedReason(c.connectionName(r.ConnectionID), r.Hostname)
		if r.Status == "error" && r.Reason == reason {
			continue
		}
		if err := q.FailCloudflareRecord(ctx, store.FailCloudflareRecordParams{Reason: reason, UpdatedAt: t, ID: r.ID}); err != nil {
			return nil, err
		}
		if from == 0 || r.ConnectionID == from {
			failed = append(failed, r.Hostname)
		}
	}
	return failed, nil
}

func strandedReason(conn, host string) string {
	return fmt.Sprintf("Cloudflare connection %s no longer reaches the zone of %s, and no other connection this domain may use has it; "+
		"give a connection's token that zone in Cloudflare, then refresh the connection (`dock cloudflare refresh <name>`)", conn, host)
}

func (c *Core) checkCloudflare(ctx context.Context, token, accountID string) (cloudflare.Account, []cloudflare.Zone, error) {
	if token == "" {
		return cloudflare.Account{}, nil, invalid("the Cloudflare API token is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, cfCheckTimeout)
	defer cancel()
	cl := &cloudflare.Client{API: c.cf.api, Token: token}
	var account cloudflare.Account
	accounts, err := cl.Accounts(ctx)
	switch {
	case err != nil && accountID == "":
		return account, nil, cfCheckErr(err, "list the token's accounts")
	case err != nil:
		account.ID = accountID
	case accountID != "":
		i := slices.IndexFunc(accounts, func(a cloudflare.Account) bool { return a.ID == accountID })
		if i < 0 {
			return account, nil, invalid("the token can't reach account %s; check the account ID, or the token's account resources", accountID)
		}
		account = accounts[i]
	case len(accounts) == 1:
		account = accounts[0]
	case len(accounts) == 0:
		return account, nil, invalid("the token reaches no Cloudflare account; give it Account › Cloudflare Tunnel › Edit on one")
	default:
		ids := make([]string, len(accounts))
		for i, a := range accounts {
			ids[i] = a.ID + " (" + a.Name + ")"
		}
		return account, nil, invalid("the token reaches %d accounts; pick one with --account-id: %s", len(accounts), strings.Join(ids, ", "))
	}
	if err := cl.VerifyToken(ctx, account.ID); err != nil {
		return account, nil, cfCheckErr(err, "verify the token")
	}
	if err := cl.CheckTunnels(ctx, account.ID); err != nil {
		return account, nil, cfCheckErr(err, "list the account's tunnels; give the token Account › Cloudflare Tunnel › Edit")
	}
	zones, err := cl.Zones(ctx, account.ID)
	if err != nil {
		return account, nil, cfCheckErr(err, "list zones; give the token Zone › Zone › Read on the zones Dock may manage")
	}

	readable := make([]bool, len(zones))
	errs := make([]error, len(zones))
	sem := make(chan struct{}, cfCheckParallel)
	var wg sync.WaitGroup
	for i, z := range zones {
		goErr(&wg, c.log, "checking a Cloudflare zone", &errs[i], func() error {
			sem <- struct{}{}
			defer func() { <-sem }()
			err := cl.CheckDNS(ctx, z.ID)
			if e, ok := cloudflare.AsError(err); ok && e.Denied() {
				return nil
			}
			readable[i] = err == nil
			return err
		})
	}
	wg.Wait()
	var usable []cloudflare.Zone
	for i, z := range zones {
		if errs[i] != nil {
			return account, nil, cfCheckErr(errs[i], "list DNS records of "+z.Name)
		}
		if readable[i] {
			usable = append(usable, z)
		}
	}
	return account, usable, nil
}

func cfCheckErr(err error, what string) error {
	e, ok := cloudflare.AsError(err)
	switch {
	case !ok:
		return err
	case e.Temporary():
		return errf(apitypes.CodeConflict, "could not %s: %v; try again", what, e)
	case e.Denied():
		return invalid("Cloudflare refused the token when Dock tried to %s (%s); check that the whole token was copied and isn't expired or revoked", what, e.Message)
	}
	return invalid("could not %s: %v", what, e)
}

func toCloudflare(r store.CloudflareConnection, zones []store.ListCloudflareZonesRow, tunnels []store.ListCloudflareTunnelsRow) apitypes.Cloudflare {
	out := apitypes.Cloudflare{
		Name: r.Name, Shared: r.Shared, AccountID: r.AccountID, AccountName: r.AccountName, Status: apitypes.CloudflareStatus(r.Status),
		StatusReason: r.StatusReason, Zones: []string{}, UsedBy: []string{}, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy,
	}
	for _, z := range zones {
		if z.CloudflareZone.ConnectionID == r.ID {
			out.Zones = append(out.Zones, z.CloudflareZone.Name)
		}
	}
	for _, t := range tunnels {
		if t.CloudflareTunnel.ConnectionID == r.ID && t.CloudflareTunnel.Want == cfPresent {
			out.UsedBy = append(out.UsedBy, t.CloudflareTunnel.ServerName)
		}
	}
	return out
}
