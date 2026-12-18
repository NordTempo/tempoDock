package certificates

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	warnBefore     = 30 * 24 * time.Hour
	criticalBefore = 7 * 24 * time.Hour
)

const (
	stageFine int64 = iota
	stageWarned
	stageCritical
	stageExpired
)

func stage(notAfter, at time.Time) int64 {
	switch left := notAfter.Sub(at); {
	case left <= 0:
		return stageExpired
	case left <= criticalBefore:
		return stageCritical
	case left <= warnBefore:
		return stageWarned
	}
	return stageFine
}

func nextStage(notAfter, at time.Time) time.Time {
	for _, t := range []time.Time{notAfter.Add(-warnBefore), notAfter.Add(-criticalBefore), notAfter} {
		if at.Before(t) {
			return t
		}
	}
	return time.Time{}
}

// Pass raises, escalates and resolves the expiry alerts of the
// certificates that serve domains, reloads them once one expired or a
// reload failed, and returns when it wants to run again (zero: no need).
func (s *Service) Pass(ctx context.Context) time.Time {
	at := now()

	s.mu.Lock()
	stale := s.stale
	for _, certs := range s.byOrg {
		stale = stale || slices.ContainsFunc(certs, func(o cert) bool { return !at.Before(o.notAfter) })
	}
	s.mu.Unlock()
	var next time.Time
	if stale && !s.refresh(ctx) {
		next = at.Add(s.d.Retry)
	}

	rows, err := s.d.Store.ListCustomCertificates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.d.Log.Error("uploaded certificates", "err", err)
		}
		return at.Add(s.d.Retry)
	}
	if !s.resolveGoneAlerts(ctx, rows) && next.IsZero() {
		next = at.Add(s.d.Retry)
	}
	if len(rows) == 0 {
		return next
	}
	byOrg := map[int64][]cert{}
	for _, r := range rows {
		byOrg[r.OrgID] = append(byOrg[r.OrgID], cert{id: r.ID, names: strings.Fields(r.Names), notAfter: r.NotAfter})
	}

	serves := map[int64][]string{}
	var reach map[int64]string
	for org, certs := range byOrg {
		domains, err := s.orgDomainsReach(ctx, org, &reach)
		if err != nil {
			if ctx.Err() == nil {
				s.d.Log.Error("uploaded certificates", "err", err)
			}
			return now().Add(s.d.Retry)
		}
		for _, d := range domains {
			if o, ok := bestCert(certs, d.Hostname, at, true); ok {
				serves[o.id] = append(serves[o.id], d.Hostname)
			}
		}
	}

	for _, r := range rows {
		want := stageFine
		if len(serves[r.ID]) > 0 {
			want = stage(r.NotAfter, at)
		}
		if want != r.Alerted && !s.alert(ctx, r, want, serves[r.ID]) {
			soon := at.Add(s.d.Retry)
			if next.IsZero() || soon.Before(next) {
				next = soon
			}
		}
		if t := nextStage(r.NotAfter, at); !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	return next
}

func (s *Service) alert(ctx context.Context, r store.CustomCertificate, stage int64, hosts []string) bool {
	key := alertKey(r.ID)
	var want alerts.Signal
	if stage == stageFine {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: key, Resolve: true, Gone: true})
	} else {
		want = alertSignal(r, stage, hosts)
		s.d.Alerts.Signal(ctx, want)
	}

	cur, open := s.d.Alerts.Open(key)
	took := !open
	if stage != stageFine {
		took = open && cur.Severity == string(want.Severity) && cur.Title == want.Title
	}
	if !took {

		return false
	}
	n, err := s.d.Store.SetCustomCertificateAlerted(ctx, store.SetCustomCertificateAlertedParams{Alerted: stage, ID: r.ID})
	if err != nil {
		s.d.Log.Error("record an uploaded certificate's alert", "certificate", r.ID, "err", err)
		return false
	}
	if n == 0 && stage != stageFine {

		s.d.Alerts.Signal(ctx, alerts.Signal{Key: key, Resolve: true, Gone: true})
	}
	return true
}

func (s *Service) resolveGoneAlerts(ctx context.Context, rows []store.CustomCertificate) bool {
	have := make(map[string]bool, len(rows))
	for _, r := range rows {
		have[alertKey(r.ID)] = true
	}
	gone := s.d.Alerts.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, alertPrefix) && !have[a.Key] })
	for _, a := range gone {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: a.Key, Resolve: true, Gone: true})
	}
	return !slices.ContainsFunc(gone, func(a store.Alert) bool { _, open := s.d.Alerts.Open(a.Key); return open })
}

func alertSignal(r store.CustomCertificate, stage int64, hosts []string) alerts.Signal {
	name := strings.Fields(r.Names)[0]
	end := r.NotAfter.UTC().Format(time.DateOnly)
	serving := hostList(hosts)
	sig := alerts.Signal{
		Key: alertKey(r.ID), Kind: apitypes.AlertCertificate, Severity: apitypes.SeverityWarning,
		Command: "dock certificate list", OrgID: r.OrgID,
		Title:   fmt.Sprintf("Certificate for %s expires on %s", name, end),
		Message: fmt.Sprintf("The certificate from %s that serves %s doesn't renew. Upload its renewal (`dock certificate add`): it takes over at once. Once it expires, Dock stops serving it and asks Let's Encrypt for these domains, which works only for public names.", r.Issuer, serving),
	}
	switch stage {
	case stageCritical:
		sig.Severity = apitypes.SeverityCritical
	case stageExpired:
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

const alertPrefix = "certificate:"

func alertKey(id int64) string { return alertPrefix + strconv.FormatInt(id, 10) }
