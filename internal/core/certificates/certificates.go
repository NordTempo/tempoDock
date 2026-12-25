// Package certificates is the orgs' uploaded certificates (ADR 0112). An
// org uploads a chain and key for names ACME can't cover: a Cloudflare
// origin certificate (Full strict), an internal or corporate CA's for LAN
// or Tailscale names, a CA the org must use. A certificate serves every
// verified domain of its org that one of its names covers, never another
// org's, instead of an on-demand certificate: it goes to the domain's
// server with its routes, as a wildcard does (ADR 0090). They don't
// renew, so the certificate worker runs Pass, which alerts 30 and 7 days
// before one expires; once it has, it is no longer sent and its domains
// get on-demand certificates again.
//
// Core authorizes and audits; a Service never sees an Actor.
package certificates

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/hostnames"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

const maxOrgCertificates = 100

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// ServesUploads reports whether a server serves uploaded
	// certificates, and its base domain for generated hostnames.
	ServesUploads(s store.Server) (base string, ok bool)
	// TunnelOnly reports whether a domain with this Cloudflare tunnel
	// status reaches its server, of this base domain, only through the
	// tunnel, whose edge has its own certificate.
	TunnelOnly(host, tunnelStatus, base string) bool
	// ApplyServers sends the servers their routes, false if one failed.
	ApplyServers(ctx context.Context, servers []store.Server) bool
	// KickWildcards wakes the certificate worker.
	KickWildcards()
}

// Deps is what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Alerts *alerts.Service
	// Box and Sealed seal each certificate's key (ADR 0041).
	Box    *secrets.Box
	Sealed secrets.Column
	// Retry is how soon Pass wants to run again after a failure.
	Retry time.Duration
}

// Service keeps the uploaded certificates. Make one with New, then Load.
type Service struct {
	d Deps

	load sync.Mutex
	mu   sync.Mutex

	byOrg map[int64][]cert

	stale bool

	sent map[int64]map[string]int64
}

// New returns the uploaded certificates' service.
func New(d Deps) *Service { return &Service{d: d} }

type cert struct {
	id       int64
	names    []string
	chain    []byte
	key      []byte
	issuer   string
	public   bool
	notAfter time.Time
}

func (o cert) covers(host string) bool {
	return slices.ContainsFunc(o.names, func(n string) bool { return nameCovers(n, host) })
}

func nameCovers(name, host string) bool {
	if base, ok := strings.CutPrefix(name, "*."); ok {
		label, rest, found := strings.Cut(host, ".")
		return found && label != "" && rest == base
	}
	return name == host
}

func bestCert(certs []cert, host string, at time.Time, expired bool) (cert, bool) {
	var best cert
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

func compareCerts(a, b cert, at time.Time) int {
	valid := func(o cert) int {
		if at.Before(o.notAfter) {
			return 1
		}
		return 0
	}
	return cmp.Or(cmp.Compare(valid(a), valid(b)), a.notAfter.Compare(b.notAfter), cmp.Compare(a.id, b.id))
}

// Load reads the certificates in force, at the daemon's start.
func (s *Service) Load(ctx context.Context) error {
	s.load.Lock()
	defer s.load.Unlock()
	rows, err := s.d.Store.ListCustomCertificates(ctx)
	if err != nil {
		return fmt.Errorf("load uploaded certificates: %w", err)
	}
	s.set(s.open(rows))
	return nil
}

func (s *Service) refresh(ctx context.Context) bool {
	s.load.Lock()
	defer s.load.Unlock()
	ok := false
	defer func() {
		s.mu.Lock()
		s.stale = !ok
		s.mu.Unlock()
	}()
	rows, err := s.d.Store.ListCustomCertificates(ctx)
	if err != nil {
		s.d.Log.Error("reload uploaded certificates", "err", err)
		return false
	}
	s.set(s.open(rows))
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		s.d.Log.Error("apply routes with uploaded certificates", "err", err)
		return false
	}
	ok = s.d.Host.ApplyServers(ctx, servers)
	return ok
}

func (s *Service) open(rows []store.CustomCertificate) map[int64][]cert {
	by := map[int64][]cert{}
	at := now()
	for _, r := range rows {
		if !at.Before(r.NotAfter) {
			continue
		}
		key, err := s.d.Box.Open(r.Key, s.keyAAD(r.OrgID, r.Fingerprint))
		if err != nil {
			s.d.Log.Error("open an uploaded certificate's key", "certificate", r.ID, "err", err)
			continue
		}
		by[r.OrgID] = append(by[r.OrgID], cert{
			id: r.ID, names: strings.Fields(r.Names), chain: []byte(r.Chain), key: key,
			issuer: r.Issuer, public: r.Public, notAfter: r.NotAfter,
		})
	}
	return by
}

func (s *Service) keyAAD(orgID int64, fingerprint string) secrets.AAD {
	return s.d.Sealed.AAD(strconv.FormatInt(orgID, 10), fingerprint)
}

func (s *Service) set(by map[int64][]cert) {
	s.mu.Lock()
	s.byOrg = by
	s.mu.Unlock()
}

// Changed reloads the certificates after an upload, a removal or an
// org's deletion, sends the servers their routes again and wakes the
// certificate worker.
func (s *Service) Changed(ctx context.Context) {
	s.refresh(ctx)
	s.d.Host.KickWildcards()
}

// Any reports whether any org has a certificate in force.
func (s *Service) Any() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byOrg) > 0
}

// Route picks the certificates for a server's routable domains, leaving
// out those reached only through a tunnel; nothing when the server
// doesn't serve uploads (serves). It returns them with the certificate
// each hostname gets, for SetSent once the server took them.
func (s *Service) Route(rows []store.ListRoutableDomainsRow, tunnelOnly map[string]bool, serves bool) ([]node.Certificate, map[string]int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.byOrg) == 0 || !serves {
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
		o, ok := bestCert(s.byOrg[d.OrgID], d.Hostname, at, false)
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

// SetSent records the certificates a server took, from Route.
func (s *Service) SetSent(serverID int64, sent map[string]int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(sent) == 0 {
		delete(s.sent, serverID)
		return
	}
	if s.sent == nil {
		s.sent = map[int64]map[string]int64{}
	}
	s.sent[serverID] = sent
}

// Covers reports whether org has a certificate in force for host.
func (s *Service) Covers(org int64, host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := bestCert(s.byOrg[org], host, now(), false)
	return ok
}

// Served is the uploaded certificate a server serves host with, for org's
// domain; false when it serves none.
func (s *Service) Served(serverID, org int64, host string) (apitypes.DomainCertificate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.sent[serverID][host]
	if !ok {
		return apitypes.DomainCertificate{}, false
	}
	i := slices.IndexFunc(s.byOrg[org], func(o cert) bool { return o.id == id })
	if i < 0 {
		return apitypes.DomainCertificate{}, false
	}
	o := s.byOrg[org][i]
	return apitypes.DomainCertificate{ID: o.id, Issuer: o.issuer, Public: o.public, NotAfter: o.notAfter}, true
}

// Add uploads a certificate for org's domains, by the user named by. It
// serves the ones it covers at once (unless one that expires later covers
// them too). req.Domain, when set, is a hostname it must cover.
func (s *Service) Add(ctx context.Context, org int64, by string, req apitypes.AddCertificateRequest) (apitypes.Certificate, error) {
	p, err := parseUpload(req.Chain, req.Key, now(), nil)
	if err != nil {
		return apitypes.Certificate{}, err
	}
	if req.Domain != "" {
		host, err := hostnames.Normalize(req.Domain)
		if err != nil {
			return apitypes.Certificate{}, err
		}
		if !(cert{names: p.names}).covers(host) {
			return apitypes.Certificate{}, invalid("the certificate is for %s, not %s; upload the one issued for %s", strings.Join(p.names, ", "), host, host)
		}
	}
	sealed, err := s.d.Box.Seal(p.keyPEM, s.keyAAD(org, p.fingerprint))
	if err != nil {
		return apitypes.Certificate{}, err
	}

	domains, err := s.orgDomains(ctx, org)
	if err != nil {
		return apitypes.Certificate{}, err
	}
	var row store.CustomCertificate
	err = s.d.Store.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountOrgCustomCertificates(ctx, org)
		if err != nil {
			return err
		}
		if n >= maxOrgCertificates {
			return invalid("the organization has %d uploaded certificates, the most it can keep; remove one it no longer needs (`dock certificate list`, `dock certificate remove`)", n)
		}
		row, err = q.CreateCustomCertificate(ctx, store.CreateCustomCertificateParams{
			OrgID: org, Names: strings.Join(p.names, " "), Chain: string(p.chainPEM), Key: sealed,
			Fingerprint: p.fingerprint, Issuer: p.issuer, Public: p.public, NotBefore: p.leaf.NotBefore, NotAfter: p.notAfter,
			CreatedBy: by, CreatedAt: now(),
		})
		return err
	})
	if store.IsUnique(err) {
		return apitypes.Certificate{}, datapanel.Errorf(apitypes.CodeConflict, "this certificate is uploaded already (`dock certificate list`)")
	}
	if err != nil {
		return apitypes.Certificate{}, err
	}
	s.Changed(ctx)
	return s.toCertificates(org, []store.CustomCertificate{row}, domains)[0], nil
}

// List returns org's uploaded certificates, newest first, with the
// domains each serves, in every project.
func (s *Service) List(ctx context.Context, org int64) ([]apitypes.Certificate, error) {
	rows, err := s.d.Store.ListOrgCustomCertificates(ctx, org)
	if err != nil {
		return nil, err
	}
	domains, err := s.orgDomains(ctx, org)
	if err != nil {
		return nil, err
	}
	return s.toCertificates(org, rows, domains), nil
}

// Remove deletes org's certificate id and returns it. Its domains get
// another upload that covers them, or on-demand certificates again.
func (s *Service) Remove(ctx context.Context, org, id int64) (store.CustomCertificate, error) {
	row, err := s.d.Store.GetCustomCertificate(ctx, store.GetCustomCertificateParams{ID: id, OrgID: org})
	if store.IsNotFound(err) {
		return row, notFound(id)
	}
	if err != nil {
		return row, err
	}
	n, err := s.d.Store.DeleteCustomCertificate(ctx, store.DeleteCustomCertificateParams{ID: id, OrgID: org})
	if err != nil {
		return row, err
	}
	if n == 0 {
		return row, notFound(id)
	}
	s.Changed(ctx)
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: alertKey(id), Resolve: true, Gone: true})
	return row, nil
}

func notFound(id int64) error {
	return datapanel.Errorf(apitypes.CodeNotFound, "certificate %d not found; see `dock certificate list`", id)
}

func (s *Service) orgDomains(ctx context.Context, org int64) ([]store.ListOrgVerifiedDomainsRow, error) {
	var reach map[int64]string
	return s.orgDomainsReach(ctx, org, &reach)
}

// orgDomainsReach is org's verified domains on servers that serve
// uploads, minus those only a tunnel reaches. reach caches the servers'
// base domains across orgs; nil loads it.
func (s *Service) orgDomainsReach(ctx context.Context, org int64, reach *map[int64]string) ([]store.ListOrgVerifiedDomainsRow, error) {
	domains, err := s.d.Store.ListOrgVerifiedDomains(ctx, org)
	if err != nil || len(domains) == 0 {
		return domains, err
	}
	if *reach == nil {
		if *reach, err = s.uploadReach(ctx); err != nil {
			return nil, err
		}
	}
	reachable := *reach
	return slices.DeleteFunc(domains, func(d store.ListOrgVerifiedDomainsRow) bool {
		base, ok := reachable[d.ServerID]
		return !ok || s.d.Host.TunnelOnly(d.Hostname, d.TunnelStatus, base)
	}), nil
}

func (s *Service) uploadReach(ctx context.Context) (map[int64]string, error) {
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	reach := make(map[int64]string, len(servers))
	for _, srv := range servers {
		if base, ok := s.d.Host.ServesUploads(srv); ok {
			reach[srv.ID] = base
		}
	}
	return reach, nil
}

func (s *Service) toCertificates(org int64, rows []store.CustomCertificate, domains []store.ListOrgVerifiedDomainsRow) []apitypes.Certificate {
	s.mu.Lock()
	certs := slices.Clone(s.byOrg[org])
	s.mu.Unlock()
	at := now()
	served := map[int64][]apitypes.CertificateDomain{}
	for _, d := range domains {
		if o, ok := bestCert(certs, d.Hostname, at, false); ok {
			served[o.id] = append(served[o.id], apitypes.CertificateDomain{Hostname: d.Hostname, Project: d.Project, Environment: d.Environment, Service: d.Service})
		}
	}
	out := make([]apitypes.Certificate, len(rows))
	for i, r := range rows {
		c := apitypes.Certificate{
			ID: r.ID, Names: strings.Fields(r.Names), Issuer: r.Issuer, Public: r.Public, Fingerprint: r.Fingerprint,
			NotBefore: r.NotBefore, NotAfter: r.NotAfter, Domains: append([]apitypes.CertificateDomain{}, served[r.ID]...),
			CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
		}
		switch {
		case !at.Before(r.NotAfter):
			c.Status = apitypes.CertificateExpired
		case len(served[r.ID]) == 0:
			c.Status = apitypes.CertificateUnused
		case r.NotAfter.Sub(at) <= warnBefore:
			c.Status = apitypes.CertificateExpiring
		default:
			c.Status = apitypes.CertificateActive
		}
		out[i] = c
	}
	return out
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}

func now() time.Time { return time.Now().UTC() }
