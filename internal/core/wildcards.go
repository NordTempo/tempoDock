package core

import (
	"cmp"
	"context"
	"crypto"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/acmedns"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cloudflare"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/dnsconn"
	"github.com/NordTempo/tempoDock/internal/core/hostcerts"
	"github.com/NordTempo/tempoDock/internal/dnsprovider"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Wildcard certificates (ADR 0090). Every direct server with TLS serves
// its generated hostnames under its base domain. With a certificate per
// hostname, each one is published in certificate-transparency logs, so
// anyone can list them. Instead Dock obtains one certificate for
// *.<base> and <base> over ACME DNS-01, writing the challenge records
// through the platform's Cloudflare or other DNS connection whose zone
// holds the base, keeps it sealed in wildcard_certificates and hands it to the base's
// servers with their routes. Caddy then serves it for every name one
// label under the base, routed or not, and issues nothing on demand
// there. Without such a zone, or before the first certificate, those
// names get on-demand certificates as before.
//
// One worker obtains and renews them, one at a time.

const (
	wildcardTimeout = 10 * time.Minute

	dnsEditPerm = "Zone › DNS › Edit"
)

type wildState struct {
	kick chan struct{}
	due  chan struct{}

	mu sync.Mutex

	certs map[string]wildCert
}

type wildCert struct {
	node.Certificate
	notAfter time.Time
}

func newWildState() wildState {
	return wildState{kick: make(chan struct{}, 1), due: make(chan struct{}, 1), certs: map[string]wildCert{}}
}

func (c *Core) kickWildcards() {
	select {
	case c.wild.kick <- struct{}{}:
	default:
	}
}

// wakeWildcards has the certificate worker look for what is due now. A
// failure that waits for a change goes on waiting: kickWildcards says
// there was one.
func (c *Core) wakeWildcards() {
	select {
	case c.wild.due <- struct{}{}:
	default:
	}
}

func (c *Core) wantWildcard(srv store.Server) {
	base, ok := wildcardBase(c.installedIngress(srv))
	if !ok {
		return
	}
	c.wild.mu.Lock()
	_, have := c.wild.certs[base]
	c.wild.mu.Unlock()
	if !have {
		c.kickWildcards()
	}
}

func (c *Core) loadWildcards(ctx context.Context) error {
	rows, err := c.store.ListWildcardCertificates(ctx)
	if err != nil {
		return fmt.Errorf("load wildcard certificates: %w", err)
	}
	for _, r := range rows {
		if r.NotAfter == nil || !now().Before(*r.NotAfter) {
			continue
		}
		key, err := c.box.Open(r.Key, sealedWildcardKey.AAD(r.BaseDomain))
		if err != nil {

			c.log.Error("open a wildcard certificate's key", "base_domain", r.BaseDomain, "err", err)
			continue
		}
		c.setWildcard(r.BaseDomain, []byte(r.Chain), key, *r.NotAfter)
	}
	return nil
}

func (c *Core) setWildcard(base string, chain, key []byte, notAfter time.Time) {
	c.wild.mu.Lock()
	defer c.wild.mu.Unlock()
	c.wild.certs[base] = wildCert{Names: acmedns.Names(base), ChainPEM: chain, KeyPEM: key, notAfter: notAfter}
}

func (c *Core) dropWildcard(base string) bool {
	c.wild.mu.Lock()
	defer c.wild.mu.Unlock()
	_, ok := c.wild.certs[base]
	delete(c.wild.certs, base)
	return ok
}

func (c *Core) serverCertificates(ctx context.Context, serverID int64) ([]node.Certificate, error) {
	c.wild.mu.Lock()
	none := len(c.wild.certs) == 0
	c.wild.mu.Unlock()
	if none {
		return nil, nil
	}
	srv, err := c.store.GetServer(ctx, serverID)
	if err != nil {
		return nil, err
	}
	base, ok := wildcardBase(c.installedIngress(srv))
	if !ok {
		return nil, nil
	}
	c.wild.mu.Lock()
	defer c.wild.mu.Unlock()
	w, ok := c.wild.certs[base]
	if !ok || !now().Before(w.notAfter) {
		return nil, nil
	}
	return []node.Certificate{w.Certificate}, nil
}

func (c *Core) localWildcardCovers(ctx context.Context, host string) (bool, error) {
	certs, err := c.serverCertificates(ctx, c.localID)
	if err != nil || len(certs) == 0 {
		return false, err
	}
	return wildcardCovers(certs[0].Names[len(certs[0].Names)-1], host), nil
}

func wildcardCovers(base, host string) bool {
	label, rest, _ := strings.Cut(host, ".")
	return base != "" && (host == base || label != "" && rest == base)
}

func wildcardBase(ing serverIngress) (string, bool) {
	return ing.baseDomain, ing.baseDomain != "" && ing.mode == apitypes.IngressDirect && !ing.plainHTTP
}

func (c *Core) wildcardBases(ctx context.Context) (map[string][]store.Server, error) {
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	bases := map[string][]store.Server{}
	for _, s := range servers {
		if base, ok := wildcardBase(c.installedIngress(s)); ok {
			bases[base] = append(bases[base], s)
		}
	}
	return bases, nil
}

// runWildcards is the certificate worker. It runs from Start until Close,
// for the wildcards, the orgs' uploaded certificates (certs.Pass, ADR
// 0112) and those of single domains (hostCerts.Pass).
//
// Its timer exists while a certificate is issued or uploaded, or an
// attempt failed: it fires at the earliest renewal (a
// third of the certificate's lifetime before it ends: 30 days for Let's
// Encrypt's 90), retry or expiry, or an upload's next expiry stage (30
// and 7 days before it ends, and the end), weeks apart once certificates
// are issued. Without a certificate to get or an upload there is none.
func (c *Core) runWildcards() {
	defer c.wg.Done()
	kicked := true
	var timer *time.Timer
	for {

		next, err := caught(c.log, "a pass over the wildcard certificates", func() (time.Time, error) { return c.wildcardPass(c.ctx, kicked), nil })
		if err != nil {
			next = now().Add(hostcerts.RetryMin)
		}
		own, err := caught(c.log, "a pass over the uploaded certificates", func() (time.Time, error) { return c.certs.Pass(c.ctx), nil })
		if err != nil {
			own = now().Add(hostcerts.RetryMin)
		}
		host, err := caught(c.log, "a pass over the domains' certificates", func() (time.Time, error) { return c.hostCerts.Pass(c.ctx, kicked), nil })
		if err != nil {
			host = now().Add(hostcerts.RetryMin)
		}
		for _, t := range []time.Time{own, host} {
			if !t.IsZero() && (next.IsZero() || t.Before(next)) {
				next = t
			}
		}
		if timer != nil {
			timer.Stop()
		}
		var wake <-chan time.Time
		if !next.IsZero() {
			timer = time.NewTimer(max(time.Until(next), time.Second))
			wake = timer.C
		}
		select {
		case <-c.ctx.Done():
			return
		case <-c.wild.kick:
			kicked = true
		case <-c.wild.due:
			kicked = false
		case <-wake:
			kicked = false
		}
	}
}

func (c *Core) wildcardPass(ctx context.Context, kicked bool) time.Time {
	bases, err := c.wildcardBases(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("wildcard certificates", "err", err)
		}
		return now().Add(hostcerts.RetryMin)
	}
	rows, err := c.store.ListWildcardCertificates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("wildcard certificates", "err", err)
		}
		return now().Add(hostcerts.RetryMin)
	}
	byBase := map[string]store.WildcardCertificate{}
	for _, r := range rows {
		byBase[r.BaseDomain] = r
	}
	for _, r := range rows {
		_, used := bases[r.BaseDomain]
		zoned := c.wildcardZoned(r.BaseDomain)
		if !used || !zoned && r.NotAfter == nil {

			c.forgetWildcard(ctx, r.BaseDomain)
			delete(byBase, r.BaseDomain)
		}
	}

	var next time.Time
	soonest := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	for _, base := range slices.Sorted(maps.Keys(bases)) {
		if ctx.Err() != nil {
			return time.Time{}
		}
		r, ok := byBase[base]
		if !ok {
			if !c.wildcardZoned(base) {
				continue
			}
			r = store.WildcardCertificate{BaseDomain: base}
		}
		if r.NotAfter != nil && !now().Before(*r.NotAfter) && c.dropWildcard(base) {

			c.applyServers(ctx, bases[base])
		}
		if wildcardAttempt(r).Due(kicked, now()) {
			r = c.issueWildcard(ctx, r, bases[base])
		}
		soonest(wildcardAttempt(r).Next(now()))
	}
	return next
}

func wildcardAttempt(r store.WildcardCertificate) hostcerts.Attempt {
	return hostcerts.Attempt{NotBefore: r.NotBefore, NotAfter: r.NotAfter, Error: r.Error, RetryAt: r.RetryAt}
}

// wildcardZoned reports whether a zone of the platform's connections,
// Cloudflare's or another DNS provider's, holds base.
func (c *Core) wildcardZoned(base string) bool {
	_, cf := c.zoneFor(0, base)
	_, other := c.dnsConns.ZoneFor(0, base)
	return cf || other
}

// certZone is the connected zone the certificate of org's domain host is
// obtained through: the longest name wins, org's own on a tie. The
// platform's may be used without sharing it, as the org has proved host
// and only its challenge record is written. For org 0, a base domain, it
// is the platform's.
func (c *Core) certZone(org int64, host string) (*store.CloudflareZone, *dnsconn.Zone) {
	name := func(cf *store.CloudflareZone, dz *dnsconn.Zone) string {
		switch {
		case cf != nil:
			return cf.Name
		case dz != nil:
			return dz.Name
		}
		return ""
	}
	cf, dz := c.managedZone(org, host)
	if org == 0 {
		return cf, dz
	}
	if pcf, pdz := c.managedZone(0, host); len(name(pcf, pdz)) > len(name(cf, dz)) {
		return pcf, pdz
	}
	return cf, dz
}

// orderCertificate gets a certificate for names, which share one
// challenge name, through the connected zone that holds them (certZone).
// attempts is how many failed before, for the provider's own backoff.
func (c *Core) orderCertificate(ctx context.Context, org int64, names []string, attempts int64) (acmedns.Certificate, *hostcerts.Failure) {
	host := strings.TrimPrefix(names[0], "*.")
	fail := func(waiting bool, reason string) (acmedns.Certificate, *hostcerts.Failure) {
		return acmedns.Certificate{}, &hostcerts.Failure{Reason: reason, Waiting: waiting}
	}
	broken := func(owner *int64, reason string) (acmedns.Certificate, *hostcerts.Failure) {
		if org != 0 && owner == nil {
			c.log.Warn("a platform DNS connection can't get a domain's certificate", "domain", host, "err", reason)
			reason = "the platform's DNS connection that holds its zone isn't working, and a platform operator has to fix it"
		}
		return fail(true, reason)
	}
	var dns acmedns.DNS
	var failure func(error) (acmedns.Certificate, *hostcerts.Failure)
	switch cfz, dz := c.certZone(org, host); {
	case cfz != nil:
		c.cf.mu.Lock()
		pause := c.cf.pauseUntil
		c.cf.mu.Unlock()
		if now().Before(pause) {
			return acmedns.Certificate{}, &hostcerts.Failure{Paused: &pause}
		}
		cc, err := c.conn(ctx, map[int64]*cfConn{}, cfz.ConnectionID)
		if err != nil {
			return fail(false, "read the Cloudflare connection: "+err.Error())
		}
		if cc.row.Status == string(apitypes.CloudflareInvalid) {
			return broken(cc.row.OrgID, fmt.Sprintf("Cloudflare connection %s has no working token: %s", cc.row.Name, cc.row.StatusReason))
		}
		dns = &cfDNS{c: c, cc: cc, zone: *cfz}
		failure = func(err error) (acmedns.Certificate, *hostcerts.Failure) {
			if _, isCF := cloudflare.AsError(err); !isCF {
				return fail(false, err.Error())
			}
			out, ferr := c.failed(ctx, cc, attempts, err, dnsEditPerm)
			if ferr != nil && !errors.Is(ferr, errRateLimited) {
				return fail(false, err.Error())
			}
			if out.retryAt == nil {
				return broken(cc.row.OrgID, "Cloudflare: "+out.reason)
			}
			return fail(false, "Cloudflare: "+out.reason)
		}
	case dz != nil:
		dc, err := c.dnsConns.Conn(ctx, dz.ConnectionID)
		if err != nil {
			return fail(false, "read the DNS connection: "+err.Error())
		}
		if dc.Row.Status == string(apitypes.CloudflareInvalid) {
			return broken(dc.Row.OrgID, fmt.Sprintf("DNS connection %s has no working credentials: %s", dc.Row.Name, dc.Row.StatusReason))
		}
		dns = &providerDNS{c: c, p: dc.Provider, zone: dz.Ref()}
		failure = func(err error) (acmedns.Certificate, *hostcerts.Failure) {
			if _, isDNS := dnsprovider.AsError(err); !isDNS {
				return fail(false, err.Error())
			}
			out, ferr := c.dnsConns.Failed(ctx, dc, attempts, err)
			if ferr != nil {
				return fail(false, err.Error())
			}
			if out.RetryAt == nil {
				return broken(dc.Row.OrgID, dz.Provider.Title()+": "+out.Reason)
			}
			return fail(false, dz.Provider.Title()+": "+out.Reason)
		}
	default:
		return fail(true, host+" isn't in a zone of a DNS connection it may use, so its certificate can't be renewed; add the zone")
	}
	key, err := c.acmeAccount(ctx)
	if err != nil {
		return fail(false, err.Error())
	}

	ictx, cancel := context.WithTimeout(ctx, wildcardTimeout)
	defer cancel()
	err = dns.CleanUp(ictx, acmedns.ChallengeName(host))
	var cert acmedns.Certificate
	if err == nil {
		cert, err = c.obtain(ictx, acmedns.Request{
			Directory: c.cfg.Caddy.ACMEDirectory, AccountKey: key, Email: c.cfg.Caddy.ACMEEmail,
			Names: names, DNS: dns, HTTPClient: c.acmeHTTP,
		})
	}
	if err == nil {
		if _, perr := tls.X509KeyPair(cert.ChainPEM, cert.KeyPEM); perr != nil {
			err = fmt.Errorf("the CA's certificate doesn't pair with its key: %w", perr)
		}
	}
	if err != nil {
		return failure(err)
	}
	return cert, nil
}

func (c *Core) issueWildcard(ctx context.Context, r store.WildcardCertificate, servers []store.Server) store.WildcardCertificate {
	base := r.BaseDomain
	cert, fail := c.orderCertificate(ctx, 0, acmedns.Names(base), r.Attempts)
	switch {
	case fail == nil:
	case ctx.Err() != nil:
		return r
	case fail.Paused != nil:
		r.RetryAt = fail.Paused
		return r
	default:
		return c.wildcardFailed(ctx, r, fail.Waiting, fail.Reason)
	}

	sealed, err := c.box.Seal(cert.KeyPEM, sealedWildcardKey.AAD(base))
	if err != nil {
		return c.wildcardFailed(ctx, r, false, err.Error())
	}
	at := now()
	if err := c.store.SaveWildcardCertificate(ctx, store.SaveWildcardCertificateParams{
		BaseDomain: base, Chain: string(cert.ChainPEM), Key: sealed, NotBefore: &cert.NotBefore, NotAfter: &cert.NotAfter, UpdatedAt: at,
	}); err != nil {
		c.log.Error("save a wildcard certificate", "base_domain", base, "err", err)
		return c.wildcardFailed(ctx, r, false, "save the certificate: "+err.Error())
	}
	renewed := r.NotAfter != nil
	c.setWildcard(base, cert.ChainPEM, cert.KeyPEM, cert.NotAfter)
	c.applyServers(ctx, servers)
	c.alerting.Signal(ctx, alerts.Signal{Key: wildcardAlertKey(base), Resolve: true})
	action, verb := "certificate.issue", "issued"
	if renewed {
		action, verb = "certificate.renew", "renewed"
	}
	c.audit(ctx, System, action, nil, nil, "*."+base,
		fmt.Sprintf("%s the certificate for *.%s and %s, valid until %s", verb, base, base, cert.NotAfter.UTC().Format(time.DateOnly)))
	c.log.Info("wildcard certificate "+verb, "base_domain", base, "not_after", cert.NotAfter)
	return store.WildcardCertificate{BaseDomain: base, Chain: string(cert.ChainPEM), Key: sealed, NotBefore: &cert.NotBefore, NotAfter: &cert.NotAfter, UpdatedAt: at}
}

func (c *Core) wildcardFailed(ctx context.Context, r store.WildcardCertificate, waiting bool, reason string) store.WildcardCertificate {
	r.Attempts++
	r.Error = reason
	r.RetryAt = nil
	if !waiting {
		at := now().Add(hostcerts.Backoff(r.Attempts))
		r.RetryAt = &at
	}
	r.UpdatedAt = now()
	if err := c.store.FailWildcardCertificate(ctx, store.FailWildcardCertificateParams{
		BaseDomain: r.BaseDomain, Error: r.Error, Attempts: r.Attempts, RetryAt: r.RetryAt, UpdatedAt: r.UpdatedAt,
	}); err != nil {
		c.log.Error("record a wildcard certificate's failure", "base_domain", r.BaseDomain, "err", err)
	}
	c.log.Warn("wildcard certificate failed", "base_domain", r.BaseDomain, "attempts", r.Attempts, "err", reason)
	if waiting || r.Attempts >= hostcerts.AlertAfter {
		title := "Certificate for *." + r.BaseDomain + " can't be issued"
		msg := reason + ". Until it is, every generated hostname under it gets a certificate of its own, published in certificate-transparency logs."
		if r.NotAfter != nil {
			title = "Certificate for *." + r.BaseDomain + " isn't renewing"
			msg = fmt.Sprintf("%s. It expires on %s; then its names go back to a certificate each.", reason, r.NotAfter.UTC().Format(time.DateOnly))
		}
		c.alerting.Signal(ctx, alerts.Signal{
			Key: wildcardAlertKey(r.BaseDomain), Kind: apitypes.AlertCertificate, Severity: apitypes.SeverityWarning,
			Title: title, Message: msg, Command: "dock address",
		})
	}
	return r
}

func (c *Core) forgetWildcard(ctx context.Context, base string) {
	if err := c.store.DeleteWildcardCertificate(ctx, base); err != nil {
		c.log.Error("delete a wildcard certificate", "base_domain", base, "err", err)
		return
	}
	c.dropWildcard(base)
	c.alerting.Signal(ctx, alerts.Signal{Key: wildcardAlertKey(base), Resolve: true})
}

func (c *Core) applyServers(ctx context.Context, servers []store.Server) bool {
	ok := true
	for _, s := range servers {
		if s.ID != c.localID && !c.online(s.ID) {
			continue
		}
		if err := c.applyRoutes(ctx, s.ID); err != nil {
			c.log.Error("apply routes with their certificates", "server", s.Name, "err", err)
			ok = false
		}
	}
	return ok
}

func wildcardAlertKey(base string) string { return "wildcard:" + base }

func (c *Core) acmeAccount(ctx context.Context) (crypto.Signer, error) {
	dir := cmp.Or(c.cfg.Caddy.ACMEDirectory, acmedns.LetsEncrypt)
	sealed, err := c.store.GetACMEAccount(ctx, dir)
	if store.IsNotFound(err) {
		_, keyPEM, kerr := acmedns.NewAccountKey()
		if kerr != nil {
			return nil, kerr
		}
		if sealed, err = c.box.Seal(keyPEM, sealedACMEKey.AAD(dir)); err != nil {
			return nil, err
		}
		if err = c.store.CreateACMEAccount(ctx, store.CreateACMEAccountParams{Directory: dir, Key: sealed, CreatedAt: now()}); err == nil {
			sealed, err = c.store.GetACMEAccount(ctx, dir)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read the ACME account: %w", err)
	}
	keyPEM, err := c.box.Open(sealed, sealedACMEKey.AAD(dir))
	if err != nil {
		return nil, fmt.Errorf("open the ACME account's key: %w", err)
	}
	return acmedns.ParseKey(keyPEM)
}

type cfDNS struct {
	c    *Core
	cc   *cfConn
	zone store.CloudflareZone
}

// providerDNS writes DNS-01 records through another provider (ADR
// 2026-12-16-dns-providers). Providers keep no comment Dock could mark
// its values with, so CleanUp removes only the values Present added in
// this attempt; one a crash left behind is harmless to the CA and stays.
type providerDNS struct {
	c     *Core
	p     dnsprovider.Provider
	zone  dnsprovider.Zone
	added map[string][]string
}

func (d *providerDNS) Present(ctx context.Context, name, value string) error {
	if err := d.p.Add(ctx, d.zone, name, "TXT", []string{value}); err != nil {
		return err
	}
	if d.added == nil {
		d.added = map[string][]string{}
	}
	d.added[name] = append(d.added[name], value)
	return nil
}

func (d *providerDNS) Wait(ctx context.Context, name string, values []string) error {
	return d.c.waitTXT(ctx, d.zone.Name, name, values)
}

func (d *providerDNS) CleanUp(ctx context.Context, name string) error {
	vals := d.added[name]
	if len(vals) == 0 {
		return nil
	}
	if err := d.p.Remove(ctx, d.zone, name, "TXT", vals); err != nil {
		return err
	}
	delete(d.added, name)
	return nil
}

func (d *cfDNS) Present(ctx context.Context, name, value string) error {
	_, err := d.cc.client.CreateRecord(ctx, d.zone.ZoneID, cloudflare.Record{Type: "TXT", Name: name, Content: value, TTL: 60, Comment: d.c.recordComment()})
	return err
}

func (d *cfDNS) Wait(ctx context.Context, name string, values []string) error {
	return d.c.waitTXT(ctx, d.zone.Name, name, values)
}

func (d *cfDNS) CleanUp(ctx context.Context, name string) error {
	recs, err := d.cc.client.RecordsNamed(ctx, d.zone.ZoneID, name)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.Type == "TXT" && r.Comment == d.c.recordComment() {
			if err := d.cc.client.DeleteRecord(ctx, d.zone.ZoneID, r.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Core) wildcards(ctx context.Context) ([]apitypes.Wildcard, error) {
	bases, err := c.wildcardBases(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListWildcardCertificates(ctx)
	if err != nil {
		return nil, err
	}
	byBase := map[string]store.WildcardCertificate{}
	for _, r := range rows {
		byBase[r.BaseDomain] = r
	}
	out := []apitypes.Wildcard{}
	for _, base := range slices.Sorted(maps.Keys(bases)) {
		w := apitypes.Wildcard{BaseDomain: base}
		for _, s := range bases[base] {
			w.Servers = append(w.Servers, s.Name)
		}
		r, ok := byBase[base]
		zoned := c.wildcardZoned(base)
		valid := ok && r.NotAfter != nil && now().Before(*r.NotAfter)
		switch {
		case valid:
			w.Status, w.NotAfter, w.Reason = apitypes.WildcardActive, r.NotAfter, r.Error
			at := hostcerts.RenewAt(*r.NotBefore, *r.NotAfter)
			w.RenewAt = &at
		case !zoned:
			w.Status = apitypes.WildcardUnavailable
			w.Reason = base + " isn't in a zone of the platform's DNS connections; add a Cloudflare connection whose token has " + dnsEditPerm + ", or another DNS provider's (`dock dns add`), to get a wildcard"
		case ok && r.Error != "":
			w.Status, w.Reason = apitypes.WildcardFailed, r.Error
		default:
			w.Status = apitypes.WildcardIssuing
		}
		if ok && r.RetryAt != nil {
			w.RetryAt = r.RetryAt
		}
		out = append(out, w)
	}
	return out, nil
}
