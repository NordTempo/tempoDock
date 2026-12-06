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
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Wildcard certificates (ADR 0090). Every direct server with TLS serves
// its generated hostnames under its base domain. With a certificate per
// hostname, each one is published in certificate-transparency logs, so
// anyone can list them. Instead Dock obtains one certificate for
// *.<base> and <base> over ACME DNS-01, writing the challenge records
// through the platform's Cloudflare connection whose zone holds the base,
// keeps it sealed in wildcard_certificates and hands it to the base's
// servers with their routes. Caddy then serves it for every name one
// label under the base, routed or not, and issues nothing on demand
// there. Without such a zone, or before the first certificate, those
// names get on-demand certificates as before.
//
// One worker obtains and renews them, one at a time.

const (
	wildcardTimeout = 10 * time.Minute

	wildcardRetryMin = 5 * time.Minute
	wildcardRetryMax = 6 * time.Hour

	wildcardAlertAfter = 3

	dnsEditPerm = "Zone › DNS › Edit"
)

type wildState struct {
	kick chan struct{}

	mu sync.Mutex

	certs map[string]wildCert
}

type wildCert struct {
	node.Certificate
	notAfter time.Time
}

func newWildState() wildState {
	return wildState{kick: make(chan struct{}, 1), certs: map[string]wildCert{}}
}

func (c *Core) kickWildcards() {
	select {
	case c.wild.kick <- struct{}{}:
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
	c.wild.certs[base] = wildCert{Certificate: node.Certificate{Names: acmedns.Names(base), ChainPEM: chain, KeyPEM: key}, notAfter: notAfter}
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
	base := certs[0].Names[len(certs[0].Names)-1]
	label, rest, _ := strings.Cut(host, ".")
	return host == base || label != "" && rest == base, nil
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
// for the wildcards and the orgs' uploaded certificates (ownCertPass,
// ADR 0112).
//
// Its timer exists while a certificate is issued or uploaded, or an
// attempt failed: it fires at the earliest wildcard renewal (a
// third of the certificate's lifetime before it ends: 30 days for Let's
// Encrypt's 90), retry or expiry, or an upload's next expiry stage (30
// and 7 days before it ends, and the end), weeks apart once certificates
// are issued. Without a wildcard to get or an upload there is none.
func (c *Core) runWildcards() {
	defer c.wg.Done()
	kicked := true
	var timer *time.Timer
	for {

		next, err := caught(c.log, "a pass over the wildcard certificates", func() (time.Time, error) { return c.wildcardPass(c.ctx, kicked), nil })
		if err != nil {
			next = now().Add(wildcardRetryMin)
		}
		own, err := caught(c.log, "a pass over the uploaded certificates", func() (time.Time, error) { return c.ownCertPass(c.ctx), nil })
		if err != nil {
			own = now().Add(wildcardRetryMin)
		}
		if !own.IsZero() && (next.IsZero() || own.Before(next)) {
			next = own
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
		return now().Add(wildcardRetryMin)
	}
	rows, err := c.store.ListWildcardCertificates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("wildcard certificates", "err", err)
		}
		return now().Add(wildcardRetryMin)
	}
	byBase := map[string]store.WildcardCertificate{}
	for _, r := range rows {
		byBase[r.BaseDomain] = r
	}
	for _, r := range rows {
		_, used := bases[r.BaseDomain]
		_, zoned := c.zoneFor(0, r.BaseDomain)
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
			if _, zoned := c.zoneFor(0, base); !zoned {
				continue
			}
			r = store.WildcardCertificate{BaseDomain: base}
		}
		if r.NotAfter != nil && !now().Before(*r.NotAfter) && c.dropWildcard(base) {

			c.applyServers(ctx, bases[base])
		}
		if wildcardDue(r, kicked, now()) {
			r = c.issueWildcard(ctx, r, bases[base])
		}
		soonest(wildcardNext(r, now()))
	}
	return next
}

func renewAt(notBefore, notAfter time.Time) time.Time {
	return notAfter.Add(-notAfter.Sub(notBefore) / 3)
}

func wildcardDue(r store.WildcardCertificate, kicked bool, at time.Time) bool {
	switch {
	case r.RetryAt != nil:
		return !at.Before(*r.RetryAt)
	case r.Error != "":
		return kicked
	case r.NotAfter == nil:
		return true
	default:
		return !at.Before(renewAt(*r.NotBefore, *r.NotAfter))
	}
}

func wildcardNext(r store.WildcardCertificate, at time.Time) time.Time {
	var next time.Time
	if r.RetryAt != nil {
		next = *r.RetryAt
	}
	if r.NotAfter != nil && at.Before(*r.NotAfter) {
		t := *r.NotAfter
		if r.Error == "" {
			t = renewAt(*r.NotBefore, *r.NotAfter)
		}
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	return next
}

func (c *Core) issueWildcard(ctx context.Context, r store.WildcardCertificate, servers []store.Server) store.WildcardCertificate {
	base := r.BaseDomain
	zone, ok := c.zoneFor(0, base)
	if !ok {
		return c.wildcardFailed(ctx, r, true, fmt.Sprintf("%s isn't in a zone of the platform's Cloudflare connections, so its certificate can't be renewed; add the zone, or its names go back to a certificate each when it expires", base))
	}
	c.cf.mu.Lock()
	pause := c.cf.pauseUntil
	c.cf.mu.Unlock()
	if now().Before(pause) {
		r.RetryAt = &pause
		return r
	}
	cc, err := c.conn(ctx, map[int64]*cfConn{}, zone.ConnectionID)
	if err != nil {
		return c.wildcardFailed(ctx, r, false, "read the Cloudflare connection: "+err.Error())
	}
	if cc.row.Status == string(apitypes.CloudflareInvalid) {
		return c.wildcardFailed(ctx, r, true, fmt.Sprintf("Cloudflare connection %s has no working token: %s", cc.row.Name, cc.row.StatusReason))
	}
	key, err := c.acmeAccount(ctx)
	if err != nil {
		return c.wildcardFailed(ctx, r, false, err.Error())
	}

	ictx, cancel := context.WithTimeout(ctx, wildcardTimeout)
	defer cancel()
	dns := &cfDNS{c: c, cc: cc, zone: zone}

	err = dns.CleanUp(ictx, acmedns.ChallengeName(base))
	var cert acmedns.Certificate
	if err == nil {
		cert, err = c.obtain(ictx, acmedns.Request{
			Directory: c.cfg.Caddy.ACMEDirectory, AccountKey: key, Email: c.cfg.Caddy.ACMEEmail,
			Domain: base, DNS: dns, HTTPClient: c.acmeHTTP,
		})
	}
	if err == nil {
		if _, perr := tls.X509KeyPair(cert.ChainPEM, cert.KeyPEM); perr != nil {
			err = fmt.Errorf("the CA's certificate doesn't pair with its key: %w", perr)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return r
		}
		if _, isCF := cloudflare.AsError(err); isCF {
			out, ferr := c.failed(ctx, cc, r.Attempts, err, dnsEditPerm)
			if ferr != nil && !errors.Is(ferr, errRateLimited) {
				return c.wildcardFailed(ctx, r, false, err.Error())
			}
			return c.wildcardFailed(ctx, r, out.retryAt == nil, "Cloudflare: "+out.reason)
		}
		return c.wildcardFailed(ctx, r, false, err.Error())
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
	c.signalAlert(ctx, alertSignal{Key: wildcardAlertKey(base), Resolve: true})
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
		at := now().Add(wildcardBackoff(r.Attempts))
		r.RetryAt = &at
	}
	r.UpdatedAt = now()
	if err := c.store.FailWildcardCertificate(ctx, store.FailWildcardCertificateParams{
		BaseDomain: r.BaseDomain, Error: r.Error, Attempts: r.Attempts, RetryAt: r.RetryAt, UpdatedAt: r.UpdatedAt,
	}); err != nil {
		c.log.Error("record a wildcard certificate's failure", "base_domain", r.BaseDomain, "err", err)
	}
	c.log.Warn("wildcard certificate failed", "base_domain", r.BaseDomain, "attempts", r.Attempts, "err", reason)
	if waiting || r.Attempts >= wildcardAlertAfter {
		title := "Certificate for *." + r.BaseDomain + " can't be issued"
		msg := reason + ". Until it is, every generated hostname under it gets a certificate of its own, published in certificate-transparency logs."
		if r.NotAfter != nil {
			title = "Certificate for *." + r.BaseDomain + " isn't renewing"
			msg = fmt.Sprintf("%s. It expires on %s; then its names go back to a certificate each.", reason, r.NotAfter.UTC().Format(time.DateOnly))
		}
		c.signalAlert(ctx, alertSignal{
			Key: wildcardAlertKey(r.BaseDomain), Kind: apitypes.AlertCertificate, Severity: apitypes.SeverityWarning,
			Title: title, Message: msg, Command: "dock address",
		})
	}
	return r
}

func wildcardBackoff(attempts int64) time.Duration {
	return min(wildcardRetryMin<<min(max(attempts-1, 0), 10), wildcardRetryMax)
}

func (c *Core) forgetWildcard(ctx context.Context, base string) {
	if err := c.store.DeleteWildcardCertificate(ctx, base); err != nil {
		c.log.Error("delete a wildcard certificate", "base_domain", base, "err", err)
		return
	}
	c.dropWildcard(base)
	c.signalAlert(ctx, alertSignal{Key: wildcardAlertKey(base), Resolve: true})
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
		_, zoned := c.zoneFor(0, base)
		valid := ok && r.NotAfter != nil && now().Before(*r.NotAfter)
		switch {
		case valid:
			w.Status, w.NotAfter, w.Reason = apitypes.WildcardActive, r.NotAfter, r.Error
			at := renewAt(*r.NotBefore, *r.NotAfter)
			w.RenewAt = &at
		case !zoned:
			w.Status = apitypes.WildcardUnavailable
			w.Reason = base + " isn't in a zone of the platform's Cloudflare connections; add one whose token has " + dnsEditPerm + " to get a wildcard"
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
