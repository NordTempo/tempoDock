package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/hostnames"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Custom hostnames for status pages (ADR 0073, phase 4). A page may also
// answer on a hostname of its org's, such as status.acme.com, pointed at
// its own address with a CNAME. Like a service's custom domain (ADR
// 0042), it is served and gets certificates only once the org proves it
// controls the name with a TXT record, unless Dock makes its record
// itself in a Cloudflare zone the org may use (ADR 0036): then it goes
// through the control plane's tunnel and is verified at once. Unverified
// claims don't block each other; the first page to verify holds it.
//
// On a control plane that is a tunnel server, the addresses under its
// base domain (a page's own, its old names', a custom hostname there)
// get records to its tunnel too (syncStatusRecords): there may be no
// wildcard record to send them there.
//
// There is no checker for it: Dock looks for the TXT record when the
// hostname is set and whenever someone asks (CheckStatusHostname).

func (c *Core) setStatusHostname(ctx context.Context, a Actor, p store.StatusPage, host string) (string, error) {
	cur := ""
	if p.Hostname != nil {
		cur = *p.Hostname
	}
	if host == "" {
		if cur == "" {
			return "", nil
		}
		err := c.store.Tx(ctx, func(q *store.Queries) error {
			if err := q.SetStatusHostRecordAbsent(ctx, store.SetStatusHostRecordAbsentParams{UpdatedAt: now(), Hostname: cur, StatusPageID: &p.ID}); err != nil {
				return err
			}
			_, err := q.SetStatusPageHostname(ctx, store.SetStatusPageHostnameParams{ID: p.ID})
			return err
		})
		if err != nil {
			return "", err
		}
		c.kickCloudflare()
		return "removed hostname " + cur, nil
	}
	host, err := hostnames.Normalize(host)
	if err != nil {
		return "", err
	}
	if host == cur {
		return "", nil
	}
	srv, err := c.store.GetLocalServer(ctx)
	if err != nil {
		return "", err
	}
	ing := c.ingressOf(srv)
	if host == statusHostname(p.Slug, p.AddressKey, ing.baseDomain) {
		return "", invalid("%s is the page's own address already; a custom hostname is one of yours, like status.example.com", host)
	}
	if isStatusAddress(host, ing.baseDomain) {

		return "", errf(apitypes.CodeHostnameTaken, "%s is a status page's own address; a custom hostname is one of yours, like status.example.com", host)
	}
	if err := reservedHostErr(a, host, ing.baseDomain); err != nil {
		return "", err
	}
	if err := c.checkStatusHost(ctx, host); err != nil {
		return "", err
	}
	if _, ok := c.statusPageHost(host); ok {
		return "", errf(apitypes.CodeHostnameTaken, "%s is another status page's address; pick another hostname", host)
	}

	var zone *store.CloudflareZone
	if _, ok := c.zoneFor(a.OrgID, host); ok && c.tunnelPort(srv) != 0 {
		z, err := c.prepareCloudflareDomain(ctx, a, srv, a.OrgID, host)
		if err != nil {
			return "", err
		}
		zone = &z
	}
	token := newVerifyToken()
	var verified bool
	t := now()
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if taken, err := q.RedirectHostnameExists(ctx, host); err != nil {
			return err
		} else if taken {
			return errf(apitypes.CodeHostnameTaken, "%s is a Cloudflare redirect; pick another hostname", host)
		}

		if err := q.SetStatusHostRecordAbsent(ctx, store.SetStatusHostRecordAbsentParams{UpdatedAt: t, Hostname: cur, StatusPageID: &p.ID}); err != nil {
			return err
		}
		params := store.SetStatusPageHostnameParams{Hostname: &host, VerifyToken: token, ID: p.ID}
		if !needsProof(a, host, false, zone != nil, ing) {
			params.VerifiedAt, verified = &t, true
		}
		if _, err := q.SetStatusPageHostname(ctx, params); err != nil {
			return err
		}
		if zone == nil {
			return nil
		}
		saved, err := q.SaveStatusPageRecord(ctx, store.SaveStatusPageRecordParams{Hostname: host, StatusPageID: &p.ID, ServerID: &srv.ID,
			ConnectionID: zone.ConnectionID, ZoneID: zone.ZoneID, UpdatedAt: t})
		if err == nil && saved == 0 {
			return errf(apitypes.CodeHostnameTaken, "Dock routes %s through Cloudflare for something else already; pick another hostname", host)
		}
		return err
	})
	if store.IsUnique(err) {
		return "", errf(apitypes.CodeHostnameTaken, "another status page holds %s; pick another hostname", host)
	}
	if err != nil {
		return "", err
	}
	if zone != nil {
		c.kickCloudflare()
	}
	what := "hostname " + host
	if !verified {
		what += " (waiting for its TXT record)"
	}
	return what, nil
}

func isStatusAddress(host, base string) bool {
	return base != "" && strings.HasPrefix(host, "status-") && strings.HasSuffix(host, "."+base)
}

func statusVerifyRecord(p store.StatusPage) apitypes.DNSRecord {
	return apitypes.DNSRecord{Type: "TXT", Name: verifyPrefix + *p.Hostname, Value: verifyValuePrefix + p.VerifyToken}
}

func (c *Core) proveStatusHostname(ctx context.Context, p store.StatusPage) (string, bool, error) {
	if p.Hostname == nil {
		return "", false, nil
	}
	if p.VerifiedAt != nil {
		return "", true, nil
	}
	host := *p.Hostname
	if err := c.checkStatusHost(ctx, host); err != nil {
		return err.Error(), false, nil
	}
	if taken, err := c.store.StatusHostnameVerified(ctx, &host); err != nil {
		return "", false, err
	} else if taken {
		return "another status page proved it controls " + host + " first", false, nil
	}
	rec := statusVerifyRecord(p)
	lctx, cancel := context.WithTimeout(ctx, verifyLookupTimeout)
	txts, err := c.lookupTXT(lctx, rec.Name)
	cancel()
	add := fmt.Sprintf("add a TXT record %s with the value %s to prove you control %s", rec.Name, rec.Value, host)
	if dnsErr, isDNS := errors.AsType[*net.DNSError](err); err != nil && (!isDNS || !dnsErr.IsNotFound) {
		return fmt.Sprintf("could not look up %s (%v); %s", rec.Name, err, add), false, nil
	}
	if !slices.ContainsFunc(txts, func(t string) bool { return strings.TrimSpace(t) == rec.Value }) {
		if len(txts) > 0 {
			add = fmt.Sprintf("the TXT record %s doesn't hold %s yet; DNS can take a few minutes", rec.Name, rec.Value)
		}
		return add, false, nil
	}
	t := now()
	n, err := c.store.VerifyStatusPageHostname(ctx, store.VerifyStatusPageHostnameParams{VerifiedAt: &t, ID: p.ID, Hostname: &host})
	switch {
	case store.IsUnique(err):
		return "another status page proved it controls " + host + " first", false, nil
	case err != nil:
		return "", false, err
	}
	if n > 0 {
		c.audit(ctx, System.InOrg(p.OrgID), "status_page.verify", nil, nil, "status page "+p.Slug, "status page "+p.Slug+": verified hostname "+host+" with its TXT record")
		c.statusPagesChanged(ctx)
	}
	return "", true, nil
}

// CheckStatusHostname looks for the TXT record of a page's hostname now
// and returns the page as it is after. Organization admins.
func (c *Core) CheckStatusHostname(ctx context.Context, a Actor, slug string) (apitypes.StatusPage, error) {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeAdmin, "checking a status page's hostname")
	if err != nil {
		return apitypes.StatusPage{}, err
	}
	if p.Hostname == nil {
		return apitypes.StatusPage{}, conflict("status page %s has no custom hostname; set one with `dock status-page hostname %s <hostname>`", slug, slug)
	}
	if _, _, err := c.proveStatusHostname(ctx, p); err != nil {
		return apitypes.StatusPage{}, err
	}
	return c.GetStatusPage(ctx, a, slug)
}

func (c *Core) statusHostnameView(ctx context.Context, p store.StatusPage, base string) (*apitypes.StatusHostname, error) {
	if p.Hostname == nil {
		return nil, nil
	}
	host := *p.Hostname
	out := &apitypes.StatusHostname{Hostname: host, Verified: p.VerifiedAt != nil, Records: []apitypes.DNSRecord{}}
	switch r, err := c.store.GetStatusPageRecord(ctx, store.GetStatusPageRecordParams{Hostname: host, StatusPageID: &p.ID}); {
	case err == nil:
		out.DNS = c.domainDNS(&r)
	case !store.IsNotFound(err):
		return nil, err
	}
	if out.DNS == nil {
		if !out.Verified {
			out.Records = append(out.Records, statusVerifyRecord(p))
		}
		if def := statusHostname(p.Slug, p.AddressKey, base); def != "" {
			out.Records = append(out.Records, apitypes.DNSRecord{Type: "CNAME", Name: host, Value: def})
		}
	}
	if out.Verified {
		out.URL = c.controlURL(host)
	} else {
		rec := statusVerifyRecord(p)
		out.Reason = fmt.Sprintf("add a TXT record %s with the value %s, then check it", rec.Name, rec.Value)
	}
	return out, nil
}

// syncStatusRecords gives every status page address under the control
// plane's base domain (statusPages.hosts: pages' own, old names',
// custom hostnames there) a Cloudflare record to its tunnel, while it
// is a tunnel server whose tunnel Dock runs, as generated hostnames
// get theirs (GenerateDomain, routeGeneratedDomains). With no
// wildcard record, nothing else sends them there. A record to another
// server's tunnel, where the control plane ran before, is sent here,
// a custom hostname's in any zone too. Records of pages' addresses
// (isStatusAddress) no page has any more are deleted; a custom
// hostname's record is added and deleted with it (setStatusHostname),
// and may be saved before the hosts map has it. Otherwise records
// stay as they are, as for a server sent back to its public IP (ADR
// 0036). Called when the pages' addresses change, on start and when
// the control plane switches; one query when nothing is missing.
// Passes run one at a time, under c.ctx: a call while one runs has
// the runner do another, which reads the hosts map as it is then, and
// returns.
func (c *Core) syncStatusRecords() {
	s := &c.statusPages
	s.rerun.Store(true)
	for s.rerun.Load() && s.syncing.CompareAndSwap(false, true) {
		func() {
			defer s.syncing.Store(false)
			for s.rerun.Swap(false) {
				c.syncStatusRecordsPass(c.ctx)
			}
		}()
	}
}

func (c *Core) syncStatusRecordsPass(ctx context.Context) {
	srv, err := c.store.GetLocalServer(ctx)
	if err != nil {
		c.log.Error("status pages: records in Cloudflare", "err", err)
		return
	}
	ing := c.ingressOf(srv)

	m := c.statusPages.hosts.Load()
	if ing.mode != apitypes.IngressCloudflareTunnel || ing.baseDomain == "" || c.managedTunnel(srv.ID) == "" || m == nil {
		return
	}
	hosts := *m
	rows, err := c.store.ListStatusPageRecords(ctx)
	if err != nil {
		c.log.Error("status pages: records in Cloudflare", "err", err)
		return
	}
	t := now()
	kick := false
	defer func() {
		if kick {
			c.kickCloudflare()
		}
	}()
	have := make(map[string]bool, len(rows))
	for _, r := range rows {
		have[r.Hostname] = true
		page, ok := hosts[r.Hostname]
		if ok && (r.ServerID == nil || *r.ServerID != srv.ID) {
			n, err := c.store.SyncStatusPageRecord(ctx, store.SyncStatusPageRecordParams{Hostname: r.Hostname, PageID: page.id, ServerID: &srv.ID,
				ConnectionID: r.ConnectionID, ZoneID: r.ZoneID, UpdatedAt: t, Custom: !isStatusAddress(r.Hostname, ing.baseDomain)})
			if err != nil {
				c.log.Error("status pages: send a record in Cloudflare to this server", "hostname", r.Hostname, "err", err)
				return
			}
			kick = kick || n > 0
		}
		if ok || !isStatusAddress(r.Hostname, ing.baseDomain) {
			continue
		}
		if err := c.store.SetStatusHostRecordAbsent(ctx, store.SetStatusHostRecordAbsentParams{UpdatedAt: t, Hostname: r.Hostname, StatusPageID: r.StatusPageID}); err != nil {
			c.log.Error("status pages: delete a record in Cloudflare", "hostname", r.Hostname, "err", err)
			return
		}
		kick = true
	}
	for host, page := range hosts {
		if have[host] || !atOrUnderBase(host, ing.baseDomain) {
			continue
		}
		z, ok := c.zoneFor(0, host)
		if !ok {
			continue
		}

		n, err := c.store.SyncStatusPageRecord(ctx, store.SyncStatusPageRecordParams{Hostname: host, PageID: page.id, ServerID: &srv.ID,
			ConnectionID: z.ConnectionID, ZoneID: z.ZoneID, UpdatedAt: t, Custom: !isStatusAddress(host, ing.baseDomain)})
		if err != nil {
			c.log.Error("status pages: add a record in Cloudflare", "hostname", host, "err", err)
			return
		}
		kick = kick || n > 0
	}
}
