package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Uploaded certificates (ADR 0112). An org uploads a chain and key for
// names ACME can't cover: a Cloudflare origin certificate (Full strict),
// an internal or corporate CA's for LAN or Tailscale names, a CA the org
// must use. A certificate serves every verified domain of its org that
// one of its names covers, never another org's, instead of an on-demand
// certificate: it goes to the domain's server with its routes, as a
// wildcard does (ADR 0090). They don't renew, so the certificate worker
// (runWildcards) alerts 30 and 7 days before one expires; once it has,
// it is no longer sent and its domains get on-demand certificates again.

const (
	maxCertChain = 64 << 10
	maxCertKey   = 16 << 10

	maxOrgCertificates = 100

	certWarnBefore     = 30 * 24 * time.Hour
	certCriticalBefore = 7 * 24 * time.Hour
)

const (
	certFine int64 = iota
	certWarned
	certCritical
	certExpired
)

type ownCerts struct {
	load sync.Mutex
	mu   sync.Mutex

	byOrg map[int64][]ownCert

	stale bool

	sent map[int64]map[string]int64
}

type ownCert struct {
	id       int64
	names    []string
	chain    []byte
	key      []byte
	issuer   string
	public   bool
	notAfter time.Time
}

func (o ownCert) covers(host string) bool {
	return slices.ContainsFunc(o.names, func(n string) bool { return nameCovers(n, host) })
}

func nameCovers(name, host string) bool {
	if base, ok := strings.CutPrefix(name, "*."); ok {
		label, rest, found := strings.Cut(host, ".")
		return found && label != "" && rest == base
	}
	return name == host
}

func bestCert(certs []ownCert, host string, at time.Time, expired bool) (ownCert, bool) {
	var best ownCert
	found := false
	for _, o := range certs {
		valid := at.Before(o.notAfter)
		if !valid && !expired || !o.covers(host) {
			continue
		}
		if !found || compareCerts(o, best, at) > 0 {
			best, found = o, true
		}
	}
	return best, found
}

func compareCerts(a, b ownCert, at time.Time) int {
	valid := func(o ownCert) int {
		if at.Before(o.notAfter) {
			return 1
		}
		return 0
	}
	return cmp.Or(cmp.Compare(valid(a), valid(b)), a.notAfter.Compare(b.notAfter), cmp.Compare(a.id, b.id))
}

func (c *Core) loadOwnCerts(ctx context.Context) error {
	c.own.load.Lock()
	defer c.own.load.Unlock()
	rows, err := c.store.ListCustomCertificates(ctx)
	if err != nil {
		return fmt.Errorf("load uploaded certificates: %w", err)
	}
	c.setOwnCerts(c.openOwnCerts(rows))
	return nil
}

func (c *Core) refreshOwnCerts(ctx context.Context) bool {
	c.own.load.Lock()
	defer c.own.load.Unlock()
	ok := false
	defer func() {
		c.own.mu.Lock()
		c.own.stale = !ok
		c.own.mu.Unlock()
	}()
	rows, err := c.store.ListCustomCertificates(ctx)
	if err != nil {
		c.log.Error("reload uploaded certificates", "err", err)
		return false
	}
	c.setOwnCerts(c.openOwnCerts(rows))
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		c.log.Error("apply routes with uploaded certificates", "err", err)
		return false
	}
	ok = c.applyServers(ctx, servers)
	return ok
}

func (c *Core) openOwnCerts(rows []store.CustomCertificate) map[int64][]ownCert {
	by := map[int64][]ownCert{}
	at := now()
	for _, r := range rows {
		if !at.Before(r.NotAfter) {
			continue
		}
		key, err := c.box.Open(r.Key, certificateKeyAAD(r.OrgID, r.Fingerprint))
		if err != nil {
			c.log.Error("open an uploaded certificate's key", "certificate", r.ID, "err", err)
			continue
		}
		by[r.OrgID] = append(by[r.OrgID], ownCert{
			id: r.ID, names: strings.Fields(r.Names), chain: []byte(r.Chain), key: key,
			issuer: r.Issuer, public: r.Public, notAfter: r.NotAfter,
		})
	}
	return by
}

func (c *Core) setOwnCerts(by map[int64][]ownCert) {
	c.own.mu.Lock()
	c.own.byOrg = by
	c.own.mu.Unlock()
}

func (c *Core) routeOwnCerts(rows []store.ListRoutableDomainsRow, tunnelOnly map[string]bool, serves bool) ([]node.Certificate, map[string]int64) {
	c.own.mu.Lock()
	defer c.own.mu.Unlock()
	if len(c.own.byOrg) == 0 || !serves {
		return nil, nil
	}
	sent := map[string]int64{}
	at := now()
	var out []node.Certificate
	index := map[int64]int{}
	seen := map[string]bool{}
	for _, d := range rows {
		if tunnelOnly[d.Hostname] || seen[d.Hostname] {
			continue
		}
		o, ok := bestCert(c.own.byOrg[d.OrgID], d.Hostname, at, false)
		if !ok {
			continue
		}
		seen[d.Hostname] = true
		sent[d.Hostname] = o.id
		i, ok := index[o.id]
		if !ok {
			i = len(out)
			index[o.id] = i
			out = append(out, node.Certificate{ChainPEM: o.chain, KeyPEM: o.key, Uploaded: true})
		}
		out[i].Names = append(out[i].Names, d.Hostname)
	}
	return out, sent
}

func (c *Core) setSent(serverID int64, sent map[string]int64) {
	c.own.mu.Lock()
	defer c.own.mu.Unlock()
	if len(sent) == 0 {
		delete(c.own.sent, serverID)
		return
	}
	if c.own.sent == nil {
		c.own.sent = map[int64]map[string]int64{}
	}
	c.own.sent[serverID] = sent
}

func (c *Core) sentCert(serverID int64, org int64, host string) (ownCert, bool) {
	c.own.mu.Lock()
	defer c.own.mu.Unlock()
	id, ok := c.own.sent[serverID][host]
	if !ok {
		return ownCert{}, false
	}
	i := slices.IndexFunc(c.own.byOrg[org], func(o ownCert) bool { return o.id == id })
	if i < 0 {
		return ownCert{}, false
	}
	return c.own.byOrg[org][i], true
}

type parsedCert struct {
	leaf        *x509.Certificate
	notAfter    time.Time
	names       []string
	chainPEM    []byte
	keyPEM      []byte
	fingerprint string
	issuer      string
	public      bool
}

func parseUpload(chainPEM, keyPEM string, at time.Time, roots *x509.CertPool) (parsedCert, error) {
	switch {
	case strings.TrimSpace(chainPEM) == "":
		return parsedCert{}, invalid("the certificate chain is empty; give the PEM file with the certificate and its intermediates (often fullchain.pem)")
	case strings.TrimSpace(keyPEM) == "":
		return parsedCert{}, invalid("the private key is empty; give the PEM file with the certificate's key (often privkey.pem or key.pem)")
	case len(chainPEM) > maxCertChain:
		return parsedCert{}, invalid("the certificate chain is larger than %d KB; give the leaf and its intermediates only", maxCertChain>>10)
	case len(keyPEM) > maxCertKey:
		return parsedCert{}, invalid("the private key is larger than %d KB; give one key in PEM", maxCertKey>>10)
	}
	var certs []*x509.Certificate
	rest := []byte(chainPEM)
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			if strings.Contains(b.Type, "PRIVATE KEY") {
				return parsedCert{}, invalid("the certificate chain holds a private key; give the key separately (--key) and only certificates in the chain")
			}
			return parsedCert{}, invalid("the certificate chain holds a %q block; give only CERTIFICATE blocks", b.Type)
		}
		cert, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return parsedCert{}, invalid("certificate %d of the chain doesn't parse: %v", len(certs)+1, err)
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return parsedCert{}, invalid("the certificate chain holds no PEM certificate; it should start with -----BEGIN CERTIFICATE-----")
	}

	key, err := parseKey([]byte(keyPEM))
	if err != nil {
		return parsedCert{}, err
	}
	pub, ok := key.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok {
		return parsedCert{}, invalid("the private key's type isn't supported; use an RSA, ECDSA or Ed25519 key")
	}
	li := slices.IndexFunc(certs, func(c *x509.Certificate) bool { return pub.Equal(c.PublicKey) })
	if li < 0 {
		return parsedCert{}, invalid("the private key doesn't belong to any certificate in the chain; check that the key and the certificate come from the same request")
	}
	leaf := certs[li]
	chain := []*x509.Certificate{leaf}
	left := slices.Delete(slices.Clone(certs), li, li+1)
	for cur := leaf; len(left) > 0; {
		i := slices.IndexFunc(left, func(p *x509.Certificate) bool {
			return bytes.Equal(cur.RawIssuer, p.RawSubject) && cur.CheckSignatureFrom(p) == nil
		})
		if i < 0 {
			break
		}
		cur = left[i]
		chain = append(chain, cur)
		left = slices.Delete(left, i, i+1)
	}
	if len(left) > 0 {
		return parsedCert{}, invalid("the chain holds %s, which didn't issue the certificate or any of its issuers; remove it", certName(left[0]))
	}

	for i, ic := range chain[1:] {
		root := i == len(chain)-2 && bytes.Equal(ic.RawIssuer, ic.RawSubject) && ic.CheckSignatureFrom(ic) == nil
		if !root && (!at.Before(ic.NotAfter) || at.Before(ic.NotBefore)) {
			return parsedCert{}, invalid("the chain's %s isn't valid now (%s to %s); get the current intermediates from the CA", certName(ic)[4:], ic.NotBefore.UTC().Format(time.DateOnly), ic.NotAfter.UTC().Format(time.DateOnly))
		}
	}

	var names []string
	for _, n := range leaf.DNSNames {
		if strings.ContainsFunc(n, unicode.IsSpace) || strings.HasSuffix(n, ".") {
			continue
		}
		n = strings.ToLower(n)
		if _, err := normalizeHostname(strings.TrimPrefix(n, "*.")); err == nil && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return parsedCert{}, invalid("the certificate names no DNS hostname (subject alternative name); Dock serves certificates by hostname, so request one with the domains in it")
	}
	switch {
	case !at.Before(leaf.NotAfter):
		return parsedCert{}, invalid("the certificate expired on %s; upload its renewal", leaf.NotAfter.UTC().Format(time.DateOnly))
	case at.Before(leaf.NotBefore):
		return parsedCert{}, invalid("the certificate isn't valid until %s; upload it then, or check the server's clock", leaf.NotBefore.UTC().Format(time.DateTime))
	}

	if !servesTLS(leaf) {
		return parsedCert{}, invalid("the certificate's extended key usage doesn't include server authentication (it may be for client authentication only), so browsers would refuse it; request one for TLS server authentication (serverAuth)")
	}
	for _, ic := range chain[1:] {
		if !servesTLS(ic) {
			return parsedCert{}, invalid("the chain's %s may not issue server certificates (its extended key usage leaves out serverAuth); get the CA's intermediates for TLS server certificates", certName(ic)[4:])
		}
	}

	var out bytes.Buffer
	for _, c := range chain {
		_ = pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return parsedCert{}, invalid("the private key can't be stored: %v", err)
	}
	keyOut := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if _, err := tls.X509KeyPair(out.Bytes(), keyOut); err != nil {
		return parsedCert{}, invalid("the certificate and key don't make a working pair: %v", err)
	}
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	_, verr := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: at})
	sum := sha256.Sum256(leaf.Raw)
	end := leaf.NotAfter
	for i, ic := range chain[1:] {
		root := i == len(chain)-2 && bytes.Equal(ic.RawIssuer, ic.RawSubject) && ic.CheckSignatureFrom(ic) == nil
		if !root && ic.NotAfter.Before(end) {
			end = ic.NotAfter
		}
	}
	return parsedCert{
		leaf: leaf, notAfter: end, names: names, chainPEM: out.Bytes(), keyPEM: keyOut,
		fingerprint: hex.EncodeToString(sum[:]), issuer: issuerName(leaf), public: verr == nil,
	}, nil
}

func servesTLS(c *x509.Certificate) bool {
	if len(c.ExtKeyUsage) == 0 && len(c.UnknownExtKeyUsage) == 0 {
		return true
	}
	return slices.ContainsFunc(c.ExtKeyUsage, func(u x509.ExtKeyUsage) bool {
		return u == x509.ExtKeyUsageServerAuth || u == x509.ExtKeyUsageAny
	})
}

func parseKey(data []byte) (crypto.Signer, error) {
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return nil, invalid("the private key holds no PEM key; it should start with -----BEGIN PRIVATE KEY----- (or RSA or EC PRIVATE KEY)")
		}
		var key any
		var err error
		switch b.Type {
		case "PRIVATE KEY":
			key, err = x509.ParsePKCS8PrivateKey(b.Bytes)
		case "RSA PRIVATE KEY":
			key, err = x509.ParsePKCS1PrivateKey(b.Bytes)
		case "EC PRIVATE KEY":
			key, err = x509.ParseECPrivateKey(b.Bytes)
		case "ENCRYPTED PRIVATE KEY":
			return nil, invalid("the private key is encrypted; decrypt it first (openssl pkey -in key.pem -out plain.pem) and upload that")
		case "CERTIFICATE":
			return nil, invalid("the key file holds a certificate; give the private key there and the certificates as the chain")
		default:
			continue
		}
		if err != nil {
			return nil, invalid("the private key doesn't parse: %v", err)
		}
		s, ok := key.(crypto.Signer)
		if !ok {
			return nil, invalid("the private key's type isn't supported; use an RSA, ECDSA or Ed25519 key")
		}
		return s, nil
	}
}

func issuerName(c *x509.Certificate) string {
	name := c.Issuer.String()
	switch {
	case c.Issuer.CommonName != "":
		name = c.Issuer.CommonName
	case len(c.Issuer.Organization) > 0:
		name = c.Issuer.Organization[0]
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
}

func certName(c *x509.Certificate) string {
	return "the certificate for " + cmp.Or(c.Subject.CommonName, c.Subject.String(), "an unnamed subject")
}

// AddCertificate uploads a certificate for the org's domains. It serves
// the ones it covers at once (unless one that expires later covers them
// too). It takes certificates.manage, which only a grant on the whole
// org holds (domains edit there): it changes how every project's
// domains are served.
func (c *Core) AddCertificate(ctx context.Context, a Actor, req apitypes.AddCertificateRequest) (apitypes.Certificate, error) {
	if err := a.requireUnlimited(apitypes.ScopeDeploy, "uploading a certificate"); err != nil {
		return apitypes.Certificate{}, err
	}
	p, err := parseUpload(req.Chain, req.Key, now(), nil)
	if err != nil {
		return apitypes.Certificate{}, err
	}
	if req.Domain != "" {
		host, err := normalizeHostname(req.Domain)
		if err != nil {
			return apitypes.Certificate{}, err
		}
		if !(ownCert{names: p.names}).covers(host) {
			return apitypes.Certificate{}, invalid("the certificate is for %s, not %s; upload the one issued for %s", strings.Join(p.names, ", "), host, host)
		}
	}
	sealed, err := c.box.Seal(p.keyPEM, certificateKeyAAD(a.OrgID, p.fingerprint))
	if err != nil {
		return apitypes.Certificate{}, err
	}

	domains, err := c.orgDomains(ctx, a.OrgID)
	if err != nil {
		return apitypes.Certificate{}, err
	}
	var row store.CustomCertificate
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountOrgCustomCertificates(ctx, a.OrgID)
		if err != nil {
			return err
		}
		if n >= maxOrgCertificates {
			return invalid("the organization has %d uploaded certificates, the most it can keep; remove one it no longer needs (`dock certificate list`, `dock certificate remove`)", n)
		}
		row, err = q.CreateCustomCertificate(ctx, store.CreateCustomCertificateParams{
			OrgID: a.OrgID, Names: strings.Join(p.names, " "), Chain: string(p.chainPEM), Key: sealed,
			Fingerprint: p.fingerprint, Issuer: p.issuer, Public: p.public, NotBefore: p.leaf.NotBefore, NotAfter: p.notAfter,
			CreatedBy: a.Name, CreatedAt: now(),
		})
		return err
	})
	if store.IsUnique(err) {
		return apitypes.Certificate{}, conflict("this certificate is uploaded already (`dock certificate list`)")
	}
	if err != nil {
		return apitypes.Certificate{}, err
	}
	c.ownCertsChanged(ctx)
	c.audit(ctx, a, "certificate.upload", nil, nil, p.names[0],
		fmt.Sprintf("uploaded a certificate for %s from %s, valid until %s", strings.Join(p.names, ", "), p.issuer, p.notAfter.UTC().Format(time.DateOnly)))
	return c.toCertificates(a.OrgID, []store.CustomCertificate{row}, domains)[0], nil
}

// ListCertificates returns the org's uploaded certificates, newest first,
// with the domains each serves, in every project: for those who manage
// them. Everyone else sees a domain's certificate on the domain.
func (c *Core) ListCertificates(ctx context.Context, a Actor) ([]apitypes.Certificate, error) {
	if err := a.requireUnlimited(apitypes.ScopeDeploy, "listing certificates"); err != nil {
		return nil, err
	}
	rows, err := c.store.ListOrgCustomCertificates(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	return c.orgCertificates(ctx, a.OrgID, rows)
}

// RemoveCertificate deletes an uploaded certificate. Its domains get
// another upload that covers them, or on-demand certificates again.
func (c *Core) RemoveCertificate(ctx context.Context, a Actor, id int64) error {
	if err := a.requireUnlimited(apitypes.ScopeDeploy, "removing a certificate"); err != nil {
		return err
	}
	row, err := c.store.GetCustomCertificate(ctx, store.GetCustomCertificateParams{ID: id, OrgID: a.OrgID})
	if store.IsNotFound(err) {
		return notFound("certificate %d not found; see `dock certificate list`", id)
	}
	if err != nil {
		return err
	}
	n, err := c.store.DeleteCustomCertificate(ctx, store.DeleteCustomCertificateParams{ID: id, OrgID: a.OrgID})
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound("certificate %d not found; see `dock certificate list`", id)
	}
	c.ownCertsChanged(ctx)
	c.signalAlert(ctx, alertSignal{Key: certAlertKey(id), Resolve: true, Gone: true})
	c.audit(ctx, a, "certificate.remove", nil, nil, strings.Fields(row.Names)[0],
		fmt.Sprintf("removed the certificate for %s from %s", strings.ReplaceAll(row.Names, " ", ", "), row.Issuer))
	return nil
}

func (c *Core) ownCertsChanged(ctx context.Context) {
	c.refreshOwnCerts(ctx)
	c.kickWildcards()
}

func (c *Core) orgDomains(ctx context.Context, org int64) ([]store.ListOrgVerifiedDomainsRow, error) {
	var reach map[int64]serverReach
	return c.orgDomainsReach(ctx, org, &reach)
}

func (c *Core) orgDomainsReach(ctx context.Context, org int64, reach *map[int64]serverReach) ([]store.ListOrgVerifiedDomainsRow, error) {
	domains, err := c.store.ListOrgVerifiedDomains(ctx, org)
	if err != nil || len(domains) == 0 {
		return domains, err
	}
	if *reach == nil {
		if *reach, err = c.uploadReach(ctx); err != nil {
			return nil, err
		}
	}
	reachable := *reach
	return slices.DeleteFunc(domains, func(d store.ListOrgVerifiedDomainsRow) bool {
		r, ok := reachable[d.ServerID]
		return !ok || tunnelOnly(d.Hostname, d.TunnelStatus, r.base)
	}), nil
}

type serverReach struct{ base string }

func (c *Core) uploadReach(ctx context.Context) (map[int64]serverReach, error) {
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	reach := make(map[int64]serverReach, len(servers))
	for _, s := range servers {
		if c.servesUploads(s) {
			reach[s.ID] = serverReach{base: c.ingressOf(s).baseDomain}
		}
	}
	return reach, nil
}

func (c *Core) servesUploads(srv store.Server) bool {
	ing := c.installedIngress(srv)
	return ing.mode == apitypes.IngressDirect && !ing.plainHTTP && c.takesUploads(srv.ID)
}

func (c *Core) anyOwnCerts() bool {
	c.own.mu.Lock()
	defer c.own.mu.Unlock()
	return len(c.own.byOrg) > 0
}

func tunnelOnly(host, status, base string) bool {
	return status != "" && (!atOrUnderBase(host, base) || recordReady(status))
}

func (c *Core) takesUploads(serverID int64) bool {
	return serverID == c.localID || c.nodes != nil && c.nodes.State(serverID).Hello.Protocol >= remote.UploadedCertProtocol
}

func (c *Core) orgCertificates(ctx context.Context, org int64, rows []store.CustomCertificate) ([]apitypes.Certificate, error) {
	domains, err := c.orgDomains(ctx, org)
	if err != nil {
		return nil, err
	}
	return c.toCertificates(org, rows, domains), nil
}

func (c *Core) toCertificates(org int64, rows []store.CustomCertificate, domains []store.ListOrgVerifiedDomainsRow) []apitypes.Certificate {
	c.own.mu.Lock()
	certs := slices.Clone(c.own.byOrg[org])
	c.own.mu.Unlock()
	at := now()
	served := map[int64][]apitypes.CertificateDomain{}
	for _, d := range domains {
		if o, ok := bestCert(certs, d.Hostname, at, false); ok {
			served[o.id] = append(served[o.id], apitypes.CertificateDomain{Hostname: d.Hostname, Project: d.Project, Environment: d.Environment, Service: d.Service})
		}
	}
	out := make([]apitypes.Certificate, len(rows))
	for i, r := range rows {
		cert := apitypes.Certificate{
			ID: r.ID, Names: strings.Fields(r.Names), Issuer: r.Issuer, Public: r.Public, Fingerprint: r.Fingerprint,
			NotBefore: r.NotBefore, NotAfter: r.NotAfter, Domains: append([]apitypes.CertificateDomain{}, served[r.ID]...),
			CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
		}
		switch {
		case !at.Before(r.NotAfter):
			cert.Status = apitypes.CertificateExpired
		case len(served[r.ID]) == 0:
			cert.Status = apitypes.CertificateUnused
		case r.NotAfter.Sub(at) <= certWarnBefore:
			cert.Status = apitypes.CertificateExpiring
		default:
			cert.Status = apitypes.CertificateActive
		}
		out[i] = cert
	}
	return out
}

func certStage(notAfter, at time.Time) int64 {
	switch left := notAfter.Sub(at); {
	case left <= 0:
		return certExpired
	case left <= certCriticalBefore:
		return certCritical
	case left <= certWarnBefore:
		return certWarned
	}
	return certFine
}

func certNextStage(notAfter, at time.Time) time.Time {
	for _, t := range []time.Time{notAfter.Add(-certWarnBefore), notAfter.Add(-certCriticalBefore), notAfter} {
		if at.Before(t) {
			return t
		}
	}
	return time.Time{}
}

func (c *Core) ownCertPass(ctx context.Context) time.Time {
	at := now()

	c.own.mu.Lock()
	stale := c.own.stale
	for _, certs := range c.own.byOrg {
		stale = stale || slices.ContainsFunc(certs, func(o ownCert) bool { return !at.Before(o.notAfter) })
	}
	c.own.mu.Unlock()
	var next time.Time
	if stale && !c.refreshOwnCerts(ctx) {
		next = at.Add(wildcardRetryMin)
	}

	rows, err := c.store.ListCustomCertificates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("uploaded certificates", "err", err)
		}
		return at.Add(wildcardRetryMin)
	}
	if !c.resolveGoneCertAlerts(ctx, rows) && next.IsZero() {
		next = at.Add(wildcardRetryMin)
	}
	if len(rows) == 0 {
		return next
	}
	byOrg := map[int64][]ownCert{}
	for _, r := range rows {
		byOrg[r.OrgID] = append(byOrg[r.OrgID], ownCert{id: r.ID, names: strings.Fields(r.Names), notAfter: r.NotAfter})
	}

	serves := map[int64][]string{}
	var reach map[int64]serverReach
	for org, certs := range byOrg {
		domains, err := c.orgDomainsReach(ctx, org, &reach)
		if err != nil {
			if ctx.Err() == nil {
				c.log.Error("uploaded certificates", "err", err)
			}
			return now().Add(wildcardRetryMin)
		}
		for _, d := range domains {
			if o, ok := bestCert(certs, d.Hostname, at, true); ok {
				serves[o.id] = append(serves[o.id], d.Hostname)
			}
		}
	}

	for _, r := range rows {
		want := certFine
		if len(serves[r.ID]) > 0 {
			want = certStage(r.NotAfter, at)
		}
		if want != r.Alerted && !c.certAlert(ctx, r, want, serves[r.ID]) {
			soon := at.Add(wildcardRetryMin)
			if next.IsZero() || soon.Before(next) {
				next = soon
			}
		}
		if t := certNextStage(r.NotAfter, at); !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	return next
}

func (c *Core) certAlert(ctx context.Context, r store.CustomCertificate, stage int64, hosts []string) bool {
	key := certAlertKey(r.ID)
	var want alertSignal
	if stage == certFine {
		c.signalAlert(ctx, alertSignal{Key: key, Resolve: true, Gone: true})
	} else {
		want = certAlertSignal(r, stage, hosts)
		c.signalAlert(ctx, want)
	}

	c.alerts.mu.Lock()
	cur, open := c.alerts.open[key]
	c.alerts.mu.Unlock()
	took := !open
	if stage != certFine {
		took = open && cur.Severity == string(want.Severity) && cur.Title == want.Title
	}
	if !took {

		return false
	}
	n, err := c.store.SetCustomCertificateAlerted(ctx, store.SetCustomCertificateAlertedParams{Alerted: stage, ID: r.ID})
	if err != nil {
		c.log.Error("record an uploaded certificate's alert", "certificate", r.ID, "err", err)
		return false
	}
	if n == 0 && stage != certFine {

		c.signalAlert(ctx, alertSignal{Key: key, Resolve: true, Gone: true})
	}
	return true
}

func (c *Core) resolveGoneCertAlerts(ctx context.Context, rows []store.CustomCertificate) bool {
	have := make(map[string]bool, len(rows))
	for _, r := range rows {
		have[certAlertKey(r.ID)] = true
	}
	var gone []string
	c.alerts.mu.Lock()
	for key := range c.alerts.open {
		if strings.HasPrefix(key, certAlertPrefix) && !have[key] {
			gone = append(gone, key)
		}
	}
	c.alerts.mu.Unlock()
	for _, key := range gone {
		c.signalAlert(ctx, alertSignal{Key: key, Resolve: true, Gone: true})
	}
	c.alerts.mu.Lock()
	defer c.alerts.mu.Unlock()
	return !slices.ContainsFunc(gone, func(key string) bool { _, open := c.alerts.open[key]; return open })
}

func certAlertSignal(r store.CustomCertificate, stage int64, hosts []string) alertSignal {
	name := strings.Fields(r.Names)[0]
	end := r.NotAfter.UTC().Format(time.DateOnly)
	serving := hostList(hosts)
	sig := alertSignal{
		Key: certAlertKey(r.ID), Kind: apitypes.AlertCertificate, Severity: apitypes.SeverityWarning,
		Command: "dock certificate list", orgID: r.OrgID,
		Title:   fmt.Sprintf("Certificate for %s expires on %s", name, end),
		Message: fmt.Sprintf("The certificate from %s that serves %s doesn't renew. Upload its renewal (`dock certificate add`): it takes over at once. Once it expires, Dock stops serving it and asks Let's Encrypt for these domains, which works only for public names.", r.Issuer, serving),
	}
	switch stage {
	case certCritical:
		sig.Severity = apitypes.SeverityCritical
	case certExpired:
		sig.Severity = apitypes.SeverityCritical
		sig.Title = fmt.Sprintf("Certificate for %s expired on %s", name, end)
		sig.Message = fmt.Sprintf("The certificate from %s is no longer served. %s get certificates from Let's Encrypt where it can issue them (public names only). Upload a renewed certificate (`dock certificate add`), or remove this one (`dock certificate remove %d`).", r.Issuer, serving, r.ID)
	}
	return sig
}

func hostList(hosts []string) string {
	const shown = 5
	if len(hosts) <= shown {
		return strings.Join(hosts, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(hosts[:shown], ", "), len(hosts)-shown)
}

const certAlertPrefix = "certificate:"

func certAlertKey(id int64) string { return certAlertPrefix + strconv.FormatInt(id, 10) }
