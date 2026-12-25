// Package hostcerts is the certificates Dock gets for one domain each (ADR
// 2026-12-25-a-certificate-for-a-home-name). A domain at a private address
// can't be visited by a certificate authority, so its certificate comes
// over DNS-01, through a connected DNS zone that holds it. Only a domain
// its organization has proved gets one. It belongs to that domain and is
// deleted with it, and it goes to the domain's server with its routes, as
// an uploaded one does.
//
// The certificate worker runs Pass, which orders one at a time.
package hostcerts

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/acmedns"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Domain is a domain that has or may need a certificate, with where
// getting it is.
type Domain = store.ListDomainCertificatesRow

// Failure is why Host.Order got no certificate.
type Failure struct {
	Reason string
	// Waiting: only a change helps, so it isn't tried again before one.
	Waiting bool
	// Paused, when set, says nothing was tried: the provider wants no
	// calls until then.
	Paused *time.Time
}

// Host is what a Service needs from the rest of Dock.
type Host interface {
	// Needs reports whether a domain's server would serve a certificate
	// for it and has no other: an uploaded one or its base domain's.
	Needs(ctx context.Context, d Domain) (bool, error)
	// Zoned reports whether a connected zone that org's certificates may
	// use holds host.
	Zoned(org int64, host string) bool
	// Order gets a certificate for names, which share one challenge name,
	// through the zone that holds them. It takes minutes.
	Order(ctx context.Context, org int64, names []string, attempts int64) (acmedns.Certificate, *Failure)
	// Serve sends the routes to the server the domain's service is on now,
	// and has the domain checked.
	Serve(ctx context.Context, d Domain)
	// Check has the domain checked, once, after a failure.
	Check(ctx context.Context, d Domain)
	// Audit records what Dock did for a domain.
	Audit(ctx context.Context, d Domain, action, summary string)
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
}

// Service keeps the certificates. Make one with New, then Load.
type Service struct {
	d Deps

	mu    sync.Mutex
	certs map[string]cert
	// turns is when each org last had an order placed, so they take turns.
	turns map[int64]time.Time
}

type cert struct {
	org        int64
	chain, key []byte
	notAfter   time.Time
}

// New returns the domains' certificates' service.
func New(d Deps) *Service {
	return &Service{d: d, certs: map[string]cert{}, turns: map[int64]time.Time{}}
}

// Load reads the certificates in force, at the daemon's start.
func (s *Service) Load(ctx context.Context) error {
	rows, err := s.d.Store.ListDomainCertificates(ctx)
	if err != nil {
		return fmt.Errorf("load the domains' certificates: %w", err)
	}
	certs := map[string]cert{}
	for _, d := range rows {
		if !attempt(d).Valid(now()) {
			continue
		}
		key, err := s.d.Box.Open(d.Key, s.aad(d))
		if err != nil {
			s.d.Log.Error("open a domain's certificate's key", "domain", d.Hostname, "err", err)
			continue
		}
		certs[d.Hostname] = cert{org: d.OrgID, chain: []byte(d.Chain), key: key, notAfter: *d.NotAfter}
	}
	s.mu.Lock()
	s.certs = certs
	s.mu.Unlock()
	return nil
}

// Has reports whether a certificate for org's domain host is in force.
func (s *Service) Has(org int64, host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.certs[host]
	return ok && o.org == org && now().Before(o.notAfter)
}

// Route picks the certificates for a server's routable domains, exact
// names before wildcards, leaving out the hostnames served says have
// another.
func (s *Service) Route(rows []store.ListRoutableDomainsRow, served func(host string) bool) []node.Certificate {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.certs) == 0 {
		return nil
	}
	var exact, wild []node.Certificate
	at := now()
	for _, d := range rows {
		o, ok := s.certs[d.Hostname]
		if !ok || o.org != d.OrgID || !at.Before(o.notAfter) || served(d.Hostname) {
			continue
		}
		c := node.Certificate{Names: []string{d.Hostname}, ChainPEM: o.chain, KeyPEM: o.key}
		if node.WildcardHost(d.Hostname) {
			wild = append(wild, c)
		} else {
			exact = append(exact, c)
		}
	}
	return append(exact, wild...)
}

// Remove drops what is kept of a domain that is being removed: the
// certificate it serves and its alert. The row goes with the domain.
func (s *Service) Remove(ctx context.Context, domainID int64, host string) {
	s.drop(host)
	s.gone(ctx, domainID)
}

// Pass gets or renews the certificate that is due next, one per call, and
// drops those that expired or that no domain needs. Orgs take turns, so
// one with many domains, or a broken zone, holds up nobody else. A paused
// provider takes no turn. It returns when to
// run again, zero when only a change (kicked) needs it.
func (s *Service) Pass(ctx context.Context, kicked bool) time.Time {
	at := now()
	if kicked {
		if err := s.d.Store.RetryWaitingDomainCertificates(ctx, &at); err != nil {
			return s.passFailed(ctx, err)
		}
	}
	rows, err := s.d.Store.ListDomainCertificates(ctx)
	if err != nil {
		return s.passFailed(ctx, err)
	}
	s.prune(ctx, rows)
	s.mu.Lock()
	sorted.StableBy(rows, func(a, b Domain) int { return s.turns[a.OrgID].Compare(s.turns[b.OrgID]) })
	s.mu.Unlock()
	var next time.Time
	ordered := false
	for _, d := range rows {
		if ctx.Err() != nil {
			return time.Time{}
		}
		a := attempt(d)
		valid := a.Valid(at)
		if !valid && s.drop(d.Hostname) {
			s.d.Host.Serve(ctx, d)
		}
		needs := false
		if d.Wanted && !d.Archived {
			if needs, err = s.d.Host.Needs(ctx, d); err != nil {
				return s.passFailed(ctx, err)
			}
		}
		if !needs || d.NotAfter == nil && !s.d.Host.Zoned(d.OrgID, d.Hostname) {
			switch {
			case valid:
				next = sooner(next, *d.NotAfter)
			case d.Tried:
				s.forget(ctx, d)
			}
			continue
		}
		if a.Due(false, at) {
			if ordered {
				next = sooner(next, at)
				continue
			}
			a, ordered = s.order(ctx, d)
		}
		next = sooner(next, a.Next(now()))
	}
	return next
}

func (s *Service) passFailed(ctx context.Context, err error) time.Time {
	if ctx.Err() == nil {
		s.d.Log.Error("the domains' certificates", "err", err)
	}
	return now().Add(RetryMin)
}

func (s *Service) order(ctx context.Context, d Domain) (a Attempt, ordered bool) {
	a = attempt(d)
	got, fail := s.d.Host.Order(ctx, d.OrgID, []string{d.Hostname}, d.Attempts)
	if fail != nil && fail.Paused != nil {
		a.RetryAt = fail.Paused
		return a, false
	}
	s.mu.Lock()
	s.turns[d.OrgID] = now()
	s.mu.Unlock()
	if fail == nil {
		saved, err := s.save(ctx, d, got)
		switch {
		case err == nil && saved:
			return Attempt{NotBefore: &got.NotBefore, NotAfter: &got.NotAfter}, true
		case err == nil:
			return Attempt{Error: "the domain is gone"}, true
		}
		fail = &Failure{Reason: "save the certificate: " + err.Error()}
	}
	if ctx.Err() != nil {
		return a, true
	}
	return s.failed(ctx, d, *fail), true
}

func (s *Service) save(ctx context.Context, d Domain, got acmedns.Certificate) (bool, error) {
	sealed, err := s.d.Box.Seal(got.KeyPEM, s.aad(d))
	if err != nil {
		return false, err
	}
	n, err := s.d.Store.SaveDomainCertificate(ctx, store.SaveDomainCertificateParams{
		DomainID: d.DomainID, ServiceID: d.ServiceID, Hostname: d.Hostname, Chain: string(got.ChainPEM), Key: sealed, NotBefore: &got.NotBefore, NotAfter: &got.NotAfter, UpdatedAt: now(),
	})
	if err != nil || n == 0 {
		return false, err
	}
	s.mu.Lock()
	s.certs[d.Hostname] = cert{org: d.OrgID, chain: got.ChainPEM, key: got.KeyPEM, notAfter: got.NotAfter}
	s.mu.Unlock()
	s.d.Host.Serve(ctx, d)
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: alertKey(d.DomainID), Resolve: true})
	action, verb := "certificate.issue", "issued"
	if d.NotAfter != nil {
		action, verb = "certificate.renew", "renewed"
	}
	s.d.Host.Audit(ctx, d, action, fmt.Sprintf("%s the certificate for %s, valid until %s", verb, d.Hostname, got.NotAfter.UTC().Format(time.DateOnly)))
	s.d.Log.Info("domain certificate "+verb, "domain", d.Hostname, "not_after", got.NotAfter)
	return true, nil
}

func (s *Service) failed(ctx context.Context, d Domain, f Failure) Attempt {
	a := Attempt{NotBefore: d.NotBefore, NotAfter: d.NotAfter, Error: f.Reason}
	attempts := d.Attempts + 1
	if !f.Waiting {
		a.RetryAt = new(now().Add(Backoff(attempts)))
	}
	s.d.Log.Warn("domain certificate failed", "domain", d.Hostname, "attempts", attempts, "err", f.Reason)
	n, err := s.d.Store.FailDomainCertificate(ctx, store.FailDomainCertificateParams{
		DomainID: d.DomainID, ServiceID: d.ServiceID, Hostname: d.Hostname, Error: f.Reason, Attempts: attempts, RetryAt: a.RetryAt, UpdatedAt: now(),
	})
	switch {
	case err != nil:
		s.d.Log.Error("record a domain certificate's failure", "domain", d.Hostname, "err", err)
	case n == 0:
		return Attempt{Error: "the domain is gone"}
	case d.NotAfter == nil:
		s.d.Host.Check(ctx, d)
	case f.Waiting || attempts >= AlertAfter:
		end := fmt.Sprintf("It expires on %s; then https fails there.", d.NotAfter.UTC().Format(time.DateOnly))
		if !a.Valid(now()) {
			end = fmt.Sprintf("It expired on %s, so https fails there.", d.NotAfter.UTC().Format(time.DateOnly))
		}
		s.d.Alerts.Signal(ctx, alerts.Signal{
			Key: alertKey(d.DomainID), Kind: apitypes.AlertCertificate, Severity: apitypes.SeverityWarning,
			Title:   "Certificate for " + d.Hostname + " isn't renewing",
			Message: f.Reason + ". " + end,
			Command: fmt.Sprintf("dock domain check %s -p %s -e %s -s %s", d.Hostname, d.Project, d.Environment, d.Service),
			OrgID:   d.OrgID, Project: d.Project, ProjectID: d.ProjectID, Environment: d.Environment, Service: d.Service, ServiceID: d.ServiceID,
		})
	}
	return a
}

func (s *Service) forget(ctx context.Context, d Domain) {
	if err := s.d.Store.DeleteDomainCertificate(ctx, d.DomainID); err != nil {
		s.d.Log.Error("delete a domain's certificate", "domain", d.Hostname, "err", err)
		return
	}
	s.gone(ctx, d.DomainID)
}

func (s *Service) gone(ctx context.Context, domainID int64) {
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: alertKey(domainID), Resolve: true, Gone: true})
}

func (s *Service) drop(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.certs[host]
	delete(s.certs, host)
	return ok
}

func (s *Service) prune(ctx context.Context, rows []Domain) {
	orgs, keys := map[string]int64{}, map[string]bool{}
	for _, d := range rows {
		orgs[d.Hostname] = d.OrgID
		keys[alertKey(d.DomainID)] = true
	}
	s.mu.Lock()
	for host, o := range s.certs {
		if org, ok := orgs[host]; !ok || org != o.org {
			delete(s.certs, host)
		}
	}
	s.mu.Unlock()
	for _, a := range s.d.Alerts.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, alertPrefix) && !keys[a.Key] }) {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: a.Key, Resolve: true, Gone: true})
	}
}

func (s *Service) aad(d Domain) secrets.AAD {
	return s.d.Sealed.AAD(strconv.FormatInt(d.DomainID, 10))
}

func attempt(d Domain) Attempt {
	return Attempt{NotBefore: d.NotBefore, NotAfter: d.NotAfter, Error: d.Error, RetryAt: d.RetryAt}
}

const alertPrefix = "domain-certificate:"

func alertKey(domainID int64) string { return alertPrefix + strconv.FormatInt(domainID, 10) }

func now() time.Time { return time.Now().UTC() }
