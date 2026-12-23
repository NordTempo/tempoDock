package outgoing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	alertQuiet   = 3 * time.Hour
	handResolved = 24 * time.Hour
	namedSites   = 3
)

// Host is what the alerts need from the rest of the daemon.
type Host interface {
	// Sender is the service an alert is about, false while it has no live
	// release.
	Sender(ctx context.Context, service int64) (Sender, bool, error)
}

// Sender is a service in an alert. Mask hides its secrets in a host.
type Sender struct {
	ProjectID                     int64
	Project, Environment, Service string
	Mask                          func(host string) string
}

type alertKey struct {
	service int64
	kind    apitypes.AlertKind
}

func (k alertKey) String() string {
	return string(k.kind) + ":service:" + strconv.FormatInt(k.service, 10)
}

// AlertKeys are the keys of the alerts Alert raises about a service.
func AlertKeys(service int64) []string {
	return []string{
		alertKey{service, apitypes.AlertOutgoingRefused}.String(),
		alertKey{service, apitypes.AlertOutgoingJump}.String(),
	}
}

type raised struct {
	last  time.Time
	hosts []string
}

// Alert raises an alert when sites refuse a service's requests or it
// suddenly makes many more, looking once per five minutes. An alert stays
// as it was raised until another site joins it, resolves after three hours
// without trouble, and one an admin resolved comes back only after those
// or for another site. After a start, the sites of an open alert, or of one
// an admin resolved in the last day, are those it finds first.
// Call it after the minute at's Add.
func (s *Service) Alert(ctx context.Context, now time.Time, at int64) error {
	found, looked, err := s.watch(ctx, at)
	if err != nil || !looked {
		return err
	}
	if s.raised == nil {
		rows, err := s.d.Store.ListResolvedOutgoingAlerts(ctx, new(now.Add(-handResolved).UTC()))
		if err != nil {
			return err
		}
		rows = append(rows, s.d.Alerts.Find(func(a store.Alert) bool {
			return a.ServiceID != nil && (a.Kind == string(apitypes.AlertOutgoingRefused) || a.Kind == string(apitypes.AlertOutgoingJump))
		})...)
		s.raised = map[alertKey]*raised{}
		for _, a := range rows {
			k := alertKey{*a.ServiceID, apitypes.AlertKind(a.Kind)}
			if a.ResolvedAt != nil && a.ClearedAt != nil {
				delete(s.raised, k)
			} else {
				s.raised[k] = &raised{last: now}
			}
		}
	}
	var failed []error
	for _, t := range found {
		if err := s.raise(ctx, t, now); err != nil {
			failed = append(failed, fmt.Errorf("service %d: %w", t.service, err))
		}
	}
	for k, r := range s.raised {
		if now.Sub(r.last) < alertQuiet {
			continue
		}
		if a, open := s.d.Alerts.Open(k.String()); open {
			if err := s.d.Store.ClearAlert(ctx, store.ClearAlertParams{At: new(now.UTC()), ID: a.ID}); err != nil {
				failed = append(failed, err)
				continue
			}
			s.d.Alerts.Resolve(ctx, k.String(), now)
		}
		if _, open := s.d.Alerts.Open(k.String()); !open {
			delete(s.raised, k)
		}
	}
	return errors.Join(failed...)
}

// raise raises the alert of a trouble when it is news: new, or with another
// site. Only then does it ask for the Sender, which opens every release of
// the service.
func (s *Service) raise(ctx context.Context, t trouble, now time.Time) error {
	r := s.raised[t.alertKey]
	var known []string
	if r != nil {
		r.last = now
		if r.hosts == nil {
			r.hosts = hostsOf(t.sites)
		}
		known = r.hosts
	}
	isKnown := func(at site) bool { return slices.Contains(known, at.host) }
	joined := slices.DeleteFunc(slices.Clone(t.sites), isKnown)
	if len(joined) == 0 || len(known) >= node.MaxOutgoingHosts {
		return nil
	}
	from, live, err := s.d.Host.Sender(ctx, t.service)
	if err != nil || !live {
		return err
	}
	hosts := slices.Concat(hostsOf(joined), known)
	if _, open := s.d.Alerts.Open(t.String()); open {
		hosts = slices.Concat(known, hostsOf(joined))
	}
	whom := "other sites"
	if hosts[0] != "" {
		whom = andMore(from.Mask(hosts[0]), len(hosts)-1)
	}
	var lines []string
	for _, at := range slices.Concat(joined, slices.DeleteFunc(t.sites, func(at site) bool { return !isKnown(at) })) {
		lines = append(lines, at.says(from.Mask(at.host)))
	}
	sig := alerts.Signal{
		Key: t.String(), Kind: t.kind, Severity: apitypes.SeverityWarning, Title: from.Project + "/" + from.Environment + "/" + from.Service,
		Command:   "dock outgoing -p " + from.Project + " -e " + from.Environment + " -s " + from.Service,
		ProjectID: from.ProjectID, ServiceID: t.service, Project: from.Project, Environment: from.Environment, Service: from.Service,
	}
	until := now.UTC().Truncate(fine * time.Second).Format("15:04 MST")
	if t.kind == apitypes.AlertOutgoingRefused {
		sig.Title += " is refused by " + whom
		sig.Message = fmt.Sprintf("In the 15 minutes to %s, %s (429 or 403).", until, listed(lines))
	} else {
		sig.Title += " calls " + whom + " far more than usual"
		sig.Message = fmt.Sprintf("In the hour to %s: %s.", until, listed(lines))
	}
	if hosts[0] != "" && from.Mask(hosts[0]) == hosts[0] {
		sig.Command += " --host " + hosts[0]
		sig.Target = &apitypes.AlertTarget{Host: hosts[0]}
	}
	s.d.Alerts.Raise(ctx, sig, now)
	if a, open := s.d.Alerts.Open(sig.Key); open && a.Message == sig.Message {
		s.raised[t.alertKey] = &raised{last: now, hosts: hosts}
	}
	return nil
}

func hostsOf(sites []site) []string {
	out := make([]string, len(sites))
	for i, at := range sites {
		out[i] = at.host
	}
	return out
}

func andMore(first string, more int) string {
	if more == 0 {
		return first
	}
	return first + " and " + strconv.Itoa(more) + " more"
}

func listed(lines []string) string {
	return andMore(strings.Join(lines[:min(len(lines), namedSites)], ", "), max(0, len(lines)-namedSites))
}

func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
