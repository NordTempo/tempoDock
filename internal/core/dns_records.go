package core

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Domains from a DNS provider's zone (ADR 2026-12-16-dns-providers): an
// A record per IPv4 and an AAAA per IPv6 address of the domain's server.
// Rows of dns_records say what Dock wants; one worker makes the provider
// match, one call at a time, adding the addresses that are missing and
// removing the values it added that are no longer the server's. Idle
// (nothing pending) it has no timer.

const dnsNameCheckTimeout = 15 * time.Second

// prepareDNSDomain checks that host, in zone z, can point at srv: the
// server takes traffic on public addresses, the connection works, and
// no record Dock didn't add points host elsewhere.
func (c *Core) prepareDNSDomain(ctx context.Context, srv store.Server, z dnsZone, host string) error {
	title := z.provider.Title()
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
		return invalid("DNS connection %s doesn't work (%s); give it new credentials with `%s`", conn.Name, conn.StatusReason, dnsSetCommand(conn))
	}
	p, err := c.dnsProvider(conn)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, dnsNameCheckTimeout)
	defer cancel()
	existing, err := p.Records(cctx, z.zone(), host)
	if err != nil {
		return dnsCheckErr(err, "look up "+host+" at "+title)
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
func (c *Core) managedZone(org int64, host string) (*store.CloudflareZone, *dnsZone) {
	cf, cfOK := c.zoneFor(org, host)
	dz, dnsOK := c.dnsZoneFor(org, host)
	switch {
	case cfOK && (!dnsOK || len(cf.Name) >= len(dz.Name)):
		return &cf, nil
	case dnsOK:
		return nil, &dz
	}
	return nil, nil
}

func (c *Core) dnsZoneForDomain(ctx context.Context, ss svcScope, host string) (*dnsZone, error) {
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
	z, ok := c.dnsZoneFor(org, host)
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
	for _, z := range c.usableDNSZones(org) {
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
	z, _ := c.dnsZoneByID(r.ConnectionID, r.ZoneName)
	dom.DNS = &apitypes.DomainDNS{Connection: z.conn, Zone: r.ZoneName, Status: dnsRecordStatus(*r), Reason: r.Reason, Provider: string(z.provider)}
	dom.DNSRecords = []apitypes.DNSRecord{}
	for _, ip := range ing.publicIPs {
		dom.DNSRecords = append(dom.DNSRecords, apitypes.DNSRecord{Type: addrType(ip), Name: dom.Hostname, Value: ip})
	}
}

func (c *Core) dnsZoneByID(connID int64, name string) (dnsZone, bool) {
	c.dns.mu.Lock()
	defer c.dns.mu.Unlock()
	for _, z := range c.dns.zones {
		if z.ConnectionID == connID && z.Name == name {
			return z, true
		}
	}
	return dnsZone{}, false
}

func addrType(ip string) string {
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() && !a.Is4In6() {
		return "AAAA"
	}
	return "A"
}

// The worker.

func (c *Core) runDNS() {
	defer c.wg.Done()
	var timer *time.Timer
	for {
		next, err := caught(c.log, "a pass of the DNS worker", func() (time.Time, error) { return c.dnsPass(c.ctx), nil })
		if err != nil {
			next = time.Now().Add(time.Minute)
		}
		if timer != nil {
			timer.Stop()
		}
		var wake <-chan time.Time
		if !next.IsZero() {
			timer = time.NewTimer(max(time.Until(next), 100*time.Millisecond))
			wake = timer.C
		}
		select {
		case <-c.ctx.Done():
			return
		case <-c.dns.kick:
		case <-wake:
		}
	}
}

type dnsConn struct {
	row store.DnsConnection
	p   dnsprovider.Provider
}

func (c *Core) dnsPass(ctx context.Context) time.Time {
	conns := map[int64]*dnsConn{}
	for range cfMaxBatches {
		due, err := c.store.ListDueDNSRecords(ctx, store.ListDueDNSRecordsParams{Now: ptr(now()), Max: cfBatch})
		if err != nil {
			if ctx.Err() == nil {
				c.log.Error("DNS worker", "err", err)
			}
			return now().Add(time.Minute)
		}
		for _, d := range due {
			if ctx.Err() != nil {
				return time.Time{}
			}
			if err := c.workDNSRecord(ctx, conns, d.DnsRecord, d.ServerID); err != nil && ctx.Err() == nil {
				c.log.Error("DNS worker", "hostname", d.DnsRecord.Hostname, "err", err)
			}
		}
		if len(due) < cfBatch {
			break
		}
	}
	at, err := c.store.NextDNSRecordRetry(ctx)
	if err != nil || len(at) == 0 || at[0] == nil {
		return time.Time{}
	}
	return *at[0]
}

func (c *Core) dnsConnFor(ctx context.Context, conns map[int64]*dnsConn, id int64) (*dnsConn, error) {
	if dc, ok := conns[id]; ok {
		return dc, nil
	}
	row, err := c.store.GetDNSConnectionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := c.dnsProvider(row)
	if err != nil {
		return nil, err
	}
	dc := &dnsConn{row: row, p: p}
	conns[id] = dc
	return dc, nil
}

// parseAdded parses dns_records.added: "TYPE value" per line.
func parseAdded(s string) map[string][]string {
	out := map[string][]string{}
	for line := range strings.Lines(s) {
		typ, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok {
			out[typ] = append(out[typ], v)
		}
	}
	return out
}

func formatAdded(m map[string][]string) string {
	var b strings.Builder
	for _, typ := range []string{"A", "AAAA"} {
		for _, v := range m[typ] {
			b.WriteString(typ + " " + v + "\n")
		}
	}
	return b.String()
}

func (c *Core) workDNSRecord(ctx context.Context, conns map[int64]*dnsConn, r store.DnsRecord, serverID int64) error {
	dc, err := c.dnsConnFor(ctx, conns, r.ConnectionID)
	if err != nil {
		return err
	}
	if dc.row.Status != string(apitypes.CloudflareOK) {
		return nil
	}
	c.dns.mu.Lock()
	pause := c.dns.pause[dc.row.ID]
	c.dns.mu.Unlock()
	if now().Before(pause) {
		_, err := c.store.UpdateDNSRecord(ctx, store.UpdateDNSRecordParams{
			Added: r.Added, Status: "pending", Reason: r.Reason, Attempts: r.Attempts, RetryAt: &pause, UpdatedAt: now(), ID: r.ID, Gen: r.Gen,
		})
		return err
	}
	present := r.Want == cfPresent && r.DomainID != nil && serverID != 0
	want := map[string][]string{}
	if present {
		srv, err := c.store.GetServer(ctx, serverID)
		if err != nil {
			return err
		}
		ing := c.ingressOf(srv)
		if ing.mode != apitypes.IngressDirect || len(ing.publicIPs) == 0 {
			return c.saveDNSOutcome(ctx, r, r.Added, cfOutcome{status: "error", reason: fmt.Sprintf(
				"server %s has no public address to point %s at (it takes traffic through a tunnel); move the environment to a server with one, or remove the domain", srv.Name, r.Hostname)})
		}
		for _, ip := range ing.publicIPs {
			want[addrType(ip)] = append(want[addrType(ip)], ip)
		}
	}
	added := parseAdded(r.Added)
	cctx, cancel := context.WithTimeout(ctx, cfCallTimeout)
	defer cancel()
	stepErr := c.syncDNSValues(cctx, dc, r, want, added)
	saveCtx := context.WithoutCancel(ctx)
	if stepErr == nil {
		c.connectionWorks(saveCtx, dnsAlertKey(dc.row.ID))
		if !present {
			n, err := c.store.DeleteDNSRecord(saveCtx, store.DeleteDNSRecordParams{ID: r.ID, Gen: r.Gen})
			if err == nil && n == 0 {
				err = c.keepAdded(saveCtx, r, formatAdded(added))
			}
			return err
		}
		err := c.saveDNSOutcome(saveCtx, r, formatAdded(added), cfOutcome{status: "ok"})
		if err == nil && r.Status != "ok" {
			c.routeReady(r.Hostname)
		}
		return err
	}
	out, err := c.dnsStepFailed(ctx, dc, r.Attempts, stepErr)
	if out.status != "" {
		if serr := c.saveDNSOutcome(saveCtx, r, formatAdded(added), out); serr != nil {
			return serr
		}
	} else if ctx.Err() != nil {
		return c.keepAdded(saveCtx, r, formatAdded(added))
	}
	return err
}

// syncDNSValues adds the values of want the provider lacks and removes
// those Dock added (added, updated as it goes) that want no longer has.
// A value counts as added before the call, so one the provider made
// before failing is still Dock's to remove.
func (c *Core) syncDNSValues(ctx context.Context, dc *dnsConn, r store.DnsRecord, want, added map[string][]string) error {
	z := dnsprovider.Zone{ID: r.ZoneID, Name: r.ZoneName}
	have := map[string][]string{}
	if len(want) > 0 {
		recs, err := dc.p.Records(ctx, z, r.Hostname)
		if err != nil {
			return err
		}
		for _, rec := range recs {
			have[rec.Type] = rec.Values
		}
	}
	for _, typ := range []string{"A", "AAAA"} {
		var add, drop []string
		for _, v := range want[typ] {
			if !slices.ContainsFunc(have[typ], func(h string) bool { return dnsprovider.Same(typ, v, h) }) {
				add = append(add, v)
			}
		}
		for _, v := range added[typ] {
			if !slices.ContainsFunc(want[typ], func(w string) bool { return dnsprovider.Same(typ, v, w) }) {
				drop = append(drop, v)
			}
		}
		if len(add) > 0 {
			for _, v := range add {
				if !slices.Contains(added[typ], v) {
					added[typ] = append(added[typ], v)
				}
			}
			if err := dc.p.Add(ctx, z, r.Hostname, typ, add); err != nil {
				return err
			}
		}
		if len(drop) > 0 {
			if err := dc.p.Remove(ctx, z, r.Hostname, typ, drop); err != nil {
				return err
			}
			added[typ] = slices.DeleteFunc(added[typ], func(v string) bool { return slices.Contains(drop, v) })
		}
	}
	return nil
}

func (c *Core) saveDNSOutcome(ctx context.Context, r store.DnsRecord, added string, out cfOutcome) error {
	n, err := c.store.UpdateDNSRecord(ctx, store.UpdateDNSRecordParams{
		Added: added, Status: out.status, Reason: out.reason, Attempts: out.attempts, RetryAt: out.retryAt, UpdatedAt: now(), ID: r.ID, Gen: r.Gen,
	})
	if err == nil && n == 0 {
		return c.keepAdded(ctx, r, added)
	}
	if err == nil && r.DomainID != nil {
		c.publishRecord(ctx, r.Hostname)
	}
	return err
}

func (c *Core) keepAdded(ctx context.Context, r store.DnsRecord, added string) error {
	return c.store.SetDNSRecordAdded(ctx, store.SetDNSRecordAddedParams{Added: added, ID: r.ID, Hostname: r.Hostname, ConnectionID: r.ConnectionID})
}

func (c *Core) dnsStepFailed(ctx context.Context, dc *dnsConn, attempts int64, err error) (cfOutcome, error) {
	e, ok := dnsprovider.AsError(err)
	if !ok && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		e, ok = &dnsprovider.Error{Kind: dnsprovider.Kind(dc.row.Provider), Op: "call the provider", Message: "no answer in time"}, true
	}
	switch {
	case ctx.Err() != nil:
		return cfOutcome{}, ctx.Err()
	case !ok:
		return cfOutcome{status: "error", reason: err.Error()}, nil
	case e.RateLimited():
		wait := e.RetryAfter
		if wait <= 0 {
			wait = cfRateLimitPause
		}
		until := now().Add(wait)
		c.dns.mu.Lock()
		c.dns.pause[dc.row.ID] = until
		c.dns.mu.Unlock()
		at := until.UTC()
		return cfOutcome{status: "pending", reason: fmt.Sprintf("%s is rate limiting Dock; trying again at %s", e.Kind.Title(), at.Format("15:04 MST")), retryAt: &at, attempts: attempts}, nil
	case e.Temporary():
		at := now().Add(min(cfRetryMin<<min(attempts, 10), cfRetryMax))
		return cfOutcome{status: "pending", reason: e.Error() + "; retrying", retryAt: &at, attempts: attempts + 1}, nil
	case e.Denied():
		vctx, cancel := context.WithTimeout(ctx, cfCallTimeout)
		_, verr := dc.p.Zones(vctx)
		cancel()
		ve, vok := dnsprovider.AsError(verr)
		if verr != nil && (!vok || ve.Temporary()) {
			return c.dnsStepFailed(ctx, dc, attempts, verr)
		}
		if vok && ve.Denied() {
			set := dnsSetCommand(dc.row)
			reason := fmt.Sprintf("%s refused the credentials (%s); give the connection new ones with `%s`", e.Kind.Title(), ve.Message, set)
			if err := c.store.SetDNSConnectionStatus(ctx, store.SetDNSConnectionStatusParams{
				Status: string(apitypes.CloudflareInvalid), StatusReason: reason, ID: dc.row.ID,
			}); err != nil {
				return cfOutcome{}, err
			}
			dc.row.Status = string(apitypes.CloudflareInvalid)
			c.log.Warn("a DNS provider refused a connection's credentials", "connection", dc.row.Name)
			c.dnsFailed(ctx, dc.row, reason+". Its records wait until then.", set)
			return cfOutcome{status: "pending", reason: "waiting for working credentials for DNS connection " + dc.row.Name, attempts: attempts}, nil
		}
		retry := "dock dns retry"
		if dc.row.OrgID != nil {
			retry = "dock dns refresh " + dc.row.Name
		}
		reason := fmt.Sprintf("%s refused (%s); the credentials of connection %s need to change DNS records, then `%s`", e.Kind.Title(), e.Message, dc.row.Name, retry)
		c.dnsFailed(ctx, dc.row, reason+".", retry)
		return cfOutcome{status: "error", reason: reason}, nil
	}
	return cfOutcome{status: "error", reason: e.Error()}, nil
}

// retryServerDNS has the records of a server's domains checked against
// its addresses again.
func (c *Core) retryServerDNS(ctx context.Context, serverID int64) {
	n, err := c.store.RetryServerDNSRecords(ctx, store.RetryServerDNSRecordsParams{UpdatedAt: now(), ServerID: serverID})
	if err != nil {
		c.log.Error("recheck DNS records of a server", "server_id", serverID, "err", err)
		return
	}
	if n > 0 {
		c.kickDNS()
	}
}
