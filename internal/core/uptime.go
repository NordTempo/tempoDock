package core

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/uptime"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const outsideTarget = "outside checks"

func (ss svcScope) uptimeTarget() uptime.Target {
	return uptime.Target{Project: ss.project, Env: ss.env, Svc: ss.svc}
}

// AddUptimeCheck adds an uptime check to a service. Project admins only.
func (c *Core) AddUptimeCheck(ctx context.Context, a Actor, ref ServiceRef, req apitypes.AddUptimeCheckRequest) (apitypes.UptimeCheck, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "adding an uptime check")
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	t := ss.uptimeTarget()
	row, err := c.uptime.Add(ctx, t, a.Name, req)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	c.auditUptimeAdds(ctx, a, ss, []store.UptimeCheck{row})
	return c.uptime.Added(ctx, t, a.Operator, row)
}

func (c *Core) auditUptimeAdds(ctx context.Context, a Actor, ss svcScope, rows []store.UptimeCheck) {
	for _, r := range rows {
		c.audit(ctx, a, "uptime.add", &ss.project, &ss.env, ss.String(), "added uptime check "+strconv.FormatInt(r.ID, 10)+" of "+r.Url)
	}
}

// CheckDomains adds an auto check (ADR 0059) for each of a service's
// verified domains without a check, the Uptime tab's "Check all
// domains", and returns the service's checks. Project admins only.
func (c *Core) CheckDomains(ctx context.Context, a Actor, ref ServiceRef) ([]apitypes.UptimeCheck, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "adding uptime checks")
	if err != nil {
		return nil, err
	}
	rows, err := c.uptime.CheckDomains(ctx, ss.uptimeTarget(), a.Name)
	if err != nil {
		return nil, err
	}
	c.auditUptimeAdds(ctx, a, ss, rows)
	return c.ListUptimeChecks(ctx, a, ref)
}

func (c *Core) autoUptimeChecks(ctx context.Context, ss svcScope, host string) {
	rows := c.uptime.AutoChecks(ctx, ss.uptimeTarget(), host, System.Name)
	c.auditUptimeAdds(ctx, System.InOrg(ss.project.OrgID), ss, rows)
}

// UpdateUptimeCheck changes a check's settings in place, keeping its
// history, and returns it with its results. The scheduler reloads at
// once: a new interval starts from now. Project admins only.
func (c *Core) UpdateUptimeCheck(ctx context.Context, a Actor, ref ServiceRef, id int64, req apitypes.UpdateUptimeCheckRequest) (apitypes.UptimeCheck, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "changing an uptime check")
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	t := ss.uptimeTarget()
	ch, changed, err := c.uptime.Update(ctx, t, id, req)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	if changed {
		c.audit(ctx, a, "uptime.update", &ss.project, &ss.env, ss.String(), fmt.Sprintf("changed uptime check %d of %s to %s", id, ch.URL, ch.Summary))
	}
	return c.uptime.Check(ctx, t, a.Operator, id)
}

// RemoveUptimeCheck removes a service's uptime check, its history and
// open alert. Project admins only.
func (c *Core) RemoveUptimeCheck(ctx context.Context, a Actor, ref ServiceRef, id int64) error {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "removing an uptime check")
	if err != nil {
		return err
	}
	url, err := c.uptime.Remove(ctx, ss.uptimeTarget(), id)
	if err != nil {
		return err
	}
	c.audit(ctx, a, "uptime.remove", &ss.project, &ss.env, ss.String(), "removed uptime check "+strconv.FormatInt(id, 10)+" of "+url)
	return nil
}

// ListUptimeChecks returns a service's uptime checks with their results:
// state, last probe, percentages, the last day's strip, incidents and
// history.
func (c *Core) ListUptimeChecks(ctx context.Context, a Actor, ref ServiceRef) ([]apitypes.UptimeCheck, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing uptime checks")
	if err != nil {
		return nil, err
	}
	return c.uptime.Checks(ctx, ss.uptimeTarget(), a.Operator)
}

// AddOutsideUptimeCheck adds an outside check to the actor's org.
// Organization admins only.
func (c *Core) AddOutsideUptimeCheck(ctx context.Context, a Actor, req apitypes.AddUptimeCheckRequest) (apitypes.UptimeCheck, error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "adding an outside uptime check"); err != nil {
		return apitypes.UptimeCheck{}, err
	}
	row, err := c.uptime.AddOutside(ctx, a.OrgID, a.Name, req)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	c.audit(ctx, a, "uptime.add", nil, nil, outsideTarget, "added outside uptime check "+strconv.FormatInt(row.ID, 10)+" of "+row.Url)
	return c.uptime.OutsideCheck(ctx, a.OrgID, a.Operator, row.ID)
}

// ListOutsideUptimeChecks returns the org's outside checks with their
// results and the status page components that show them. Anyone who
// reads status pages.
func (c *Core) ListOutsideUptimeChecks(ctx context.Context, a Actor) ([]apitypes.UptimeCheck, error) {
	if err := a.require(apitypes.ScopeRead, "reading status pages"); err != nil {
		return nil, err
	}
	return c.uptime.OutsideChecks(ctx, a.OrgID, a.Operator)
}

// UpdateOutsideUptimeCheck changes an outside check's settings in
// place, keeping its history. Organization admins.
func (c *Core) UpdateOutsideUptimeCheck(ctx context.Context, a Actor, id int64, req apitypes.UpdateUptimeCheckRequest) (apitypes.UptimeCheck, error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "changing an outside uptime check"); err != nil {
		return apitypes.UptimeCheck{}, err
	}
	ch, changed, err := c.uptime.UpdateOutside(ctx, a.OrgID, id, req)
	if err != nil {
		return apitypes.UptimeCheck{}, err
	}
	if changed {
		c.audit(ctx, a, "uptime.update", nil, nil, outsideTarget,
			fmt.Sprintf("changed outside uptime check %d of %s to %s", id, ch.URL, ch.Summary))
	}
	return c.uptime.OutsideCheck(ctx, a.OrgID, a.Operator, id)
}

// RemoveOutsideUptimeCheck removes an outside check, its history, its
// open alert and the status page components' sources that name it.
// Organization admins.
func (c *Core) RemoveOutsideUptimeCheck(ctx context.Context, a Actor, id int64) error {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "removing an outside uptime check"); err != nil {
		return err
	}
	url, dropped, err := c.uptime.RemoveOutside(ctx, a.OrgID, id)
	if err != nil {
		return err
	}
	summary := "removed outside uptime check " + strconv.FormatInt(id, 10) + " of " + url
	if len(dropped) > 0 {
		summary += "; status page components no longer showing it: " + strings.Join(dropped, ", ")
	}
	c.audit(ctx, a, "uptime.remove", nil, nil, outsideTarget, summary)
	if len(dropped) > 0 {
		c.statusPagesChanged(ctx)
	}
	return nil
}

// serverLabel is how a probing server is named to actor: by name for
// operators, else "the control plane" or "another server", as an
// organization doesn't see the platform's servers (ADR 0027).
func (c *Core) serverLabel(name string, operator bool) string {
	switch {
	case operator:
		return name
	case name == c.localName():
		return "the control plane"
	}
	return "another server"
}

// uptimeHost is core as the uptime checks' uptime.Host.
type uptimeHost struct{ c *Core }

var _ uptime.Host = uptimeHost{}

func (h uptimeHost) LocalName() string                   { return h.c.localName() }
func (h uptimeHost) Runtime(serverID int64) node.Runtime { return h.c.connected(serverID) }
func (h uptimeHost) Protocol(serverID int64) int         { return h.c.nodes.State(serverID).Hello.Protocol }
func (h uptimeHost) Asleep(envID int64) bool             { return h.c.isAsleep(envID) }
func (h uptimeHost) Muted(checkID, serviceID int64) bool { return h.c.checkMuted(checkID, serviceID) }
func (h uptimeHost) Go(what string, fn func())           { h.c.goCounted(what, fn) }

func (h uptimeHost) ServerLabel(name string, operator bool) string {
	return h.c.serverLabel(name, operator)
}

func (h uptimeHost) LookupIP(ctx context.Context, host string) ([]netip.Addr, error) {
	return h.c.lookupIP(ctx, host)
}

func (h uptimeHost) ProbeKey(serviceID int64, mode apitypes.AccessMode, sealedKey []byte) ([]byte, error) {
	if mode == apitypes.AccessLogin {
		return h.c.box.Open(sealedKey, accessKeyAAD(serviceID))
	}
	return h.c.probeKey(serviceID), nil
}

func (h uptimeHost) AlertDown(ctx context.Context, d uptime.Down) {
	h.c.signalAlert(ctx, uptimeAlert(d))
}

func uptimeAlert(d uptime.Down) alertSignal {
	chk := d.Check
	s := alertSignal{Key: uptime.Key(chk.ID), Kind: apitypes.AlertUptimeDown, Severity: apitypes.SeverityCritical, Title: d.Title, Message: d.Message}
	if chk.ServiceID == 0 {
		s.orgID = chk.OrgID
	} else {
		s.Project, s.Environment, s.Service = chk.Project, chk.Environment, chk.Service
		s.projectID, s.serviceID = chk.ProjectID, chk.ServiceID
	}
	return s
}

func (h uptimeHost) ResolveAlert(ctx context.Context, key string, gone bool) {
	h.c.signalAlert(ctx, alertSignal{Key: key, Resolve: true, Gone: gone})
}

func (h uptimeHost) ResolveAlertNow(ctx context.Context, key string, at time.Time) {
	h.c.resolveAlertNow(ctx, key, at)
}

func (h uptimeHost) AlertOpen(checkID int64) bool {
	h.c.alerts.mu.Lock()
	defer h.c.alerts.mu.Unlock()
	_, open := h.c.alerts.open[uptime.Key(checkID)]
	return open
}

func (h uptimeHost) OpenDownAlerts() []string {
	h.c.alerts.mu.Lock()
	defer h.c.alerts.mu.Unlock()
	var keys []string
	for key, a := range h.c.alerts.open {
		if a.Kind == string(apitypes.AlertUptimeDown) {
			keys = append(keys, key)
		}
	}
	return keys
}

func (h uptimeHost) Publish(chk store.ListUptimeScheduleRow, ev apitypes.Event) {
	if chk.ServiceID == 0 {

		h.c.bus.publish(busEvent{orgID: chk.OrgID, ev: ev})
		return
	}
	ss := svcScope{envScope{
		store.Project{ID: chk.ProjectID, OrgID: chk.OrgID, Name: chk.Project},
		store.Environment{ID: chk.EnvironmentID, Name: chk.Environment},
	}, store.Service{ID: chk.ServiceID, Name: chk.Service}}
	h.c.publish(ss, ev)
}

func (h uptimeHost) WatchServers() (<-chan struct{}, func()) {
	sub := h.c.bus.subscribe(func(e busEvent) bool { return e.ev.Type == apitypes.EventServer })
	changed, done := make(chan struct{}, 1), make(chan struct{})
	h.c.goCaught("watching servers for uptime checks", func() {
		for {
			select {
			case <-done:
				return
			case <-sub.ch:
				sub.takeLagged()
				select {
				case changed <- struct{}{}:
				default:
				}
			}
		}
	})
	return changed, func() {
		close(done)
		sub.close()
	}
}
