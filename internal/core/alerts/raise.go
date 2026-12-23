package alerts

import (
	"context"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Signal raises s, or resolves its key with s.Resolve, now.
func (s *Service) Signal(ctx context.Context, sig Signal) {
	s.Apply(ctx, sig, time.Now())
}

// Apply raises sig, or resolves its key with sig.Resolve (at once with
// sig.Gone), at now.
func (s *Service) Apply(ctx context.Context, sig Signal, now time.Time) {
	switch {
	case sig.Resolve && sig.Gone:
		s.ResolveNow(ctx, sig.Key, now)
	case sig.Resolve:
		s.Resolve(ctx, sig.Key, now)
	default:
		s.Raise(ctx, sig, now)
	}
}

// Raise opens an alert for sig.Key, or updates the open one when its
// severity, title or message changed. A new alert, or one whose severity
// went up, is sent to the channels. An open alert whose condition had
// cleared (it was settling) is the same alert again: its count goes up
// and nothing is sent. A deploy or backup alert whose target changed
// (another release or backup failed) counts too and is sent as
// "repeated" (ADR 0097).
func (s *Service) Raise(ctx context.Context, sig Signal, now time.Time) {
	t := now.UTC()
	muted := s.d.Host.Muted(sig)
	release, ok := s.hold(ctx, sig.Key)
	if !ok {
		return
	}
	defer release()
	s.writes.RLock()
	if name := s.d.Host.ProjectName(sig.ProjectID, sig.Project); name != sig.Project {
		sig.Title = strings.Replace(sig.Title, sig.Project+"/", name+"/", 1)
		sig.Command = strings.Replace(sig.Command, "-p "+sig.Project+" ", "-p "+name+" ", 1)
		sig.Project = name
	}
	if name := s.d.Host.EnvironmentName(sig.ServiceID, sig.Environment); name != sig.Environment {
		sig.Title = strings.Replace(sig.Title, sig.Project+"/"+sig.Environment+"/", sig.Project+"/"+name+"/", 1)
		sig.Command = strings.Replace(sig.Command, "-e "+sig.Environment+" ", "-e "+name+" ", 1)
		sig.Environment = name
	}
	s.mu.Lock()
	if cs, ok := s.causes[sig.Key]; ok {
		sig = withCause(sig, cs)
	}
	cur, ok := s.open[sig.Key]
	s.mu.Unlock()
	target := TargetJSON(sig.Target)
	if ok {
		back := cur.ClearedAt != nil
		if !back && cur.Severity == string(sig.Severity) && cur.Title == sig.Title && cur.Message == sig.Message && cur.Project == sig.Project && cur.Server == sig.Server &&
			cur.Command == sig.Command && cur.Target == target {
			s.writes.RUnlock()
			return
		}
		escalated := SeverityRank(sig.Severity) > SeverityRank(apitypes.AlertSeverity(cur.Severity))
		repeated := Repeats(apitypes.AlertKind(cur.Kind)) && cur.Target != target
		count := max(cur.Count, 1)
		if back || repeated {
			count++
		}
		err := s.d.Store.UpdateAlert(ctx, store.UpdateAlertParams{
			Severity: string(sig.Severity), Title: sig.Title, Message: sig.Message, Project: sig.Project, Server: sig.Server, Command: sig.Command, Target: target,
			Count: count, UpdatedAt: t, ID: cur.ID,
		})
		if err != nil {
			s.writes.RUnlock()
			s.d.Log.Error("update alert", "alert", sig.Key, "err", err)
			return
		}
		s.mu.Lock()
		if latest, still := s.open[sig.Key]; still {
			cur = latest
		}
		cur.Severity, cur.Title, cur.Message, cur.Project, cur.UpdatedAt = string(sig.Severity), sig.Title, sig.Message, sig.Project, t
		cur.Server, cur.Command, cur.Target, cur.Count, cur.ClearedAt = sig.Server, sig.Command, target, count, nil
		s.open[sig.Key] = cur
		s.mu.Unlock()
		s.writes.RUnlock()
		s.d.Host.Publish(cur)
		switch {
		case cur.MutedBy != nil:
		case escalated:
			s.d.Host.Notify(ctx, cur, "escalated", now)
		case repeated:
			s.d.Host.Notify(ctx, cur, "repeated", now)
		}
		return
	}
	var pid, sid, mid *int64
	if muted != 0 {
		mid = &muted
	}
	if sig.ProjectID != 0 {
		pid = &sig.ProjectID
	}
	if sig.ServiceID != 0 {
		sid = &sig.ServiceID
	}
	row, err := s.d.Store.OpenAlert(ctx, store.OpenAlertParams{
		Key: sig.Key, Kind: string(sig.Kind), Severity: string(sig.Severity), Title: sig.Title, Message: sig.Message,
		Project: sig.Project, Environment: sig.Environment, Service: sig.Service, Server: sig.Server, OpenedAt: t, UpdatedAt: t, ProjectID: pid, ServiceID: sid,
		Command: sig.Command, Target: target, OrgID: s.org(ctx, sig), MutedBy: mid,
	})
	if err != nil {
		s.writes.RUnlock()
		s.d.Log.Error("open alert", "alert", sig.Key, "err", err)
		return
	}
	s.mu.Lock()
	s.open[sig.Key] = row
	s.mu.Unlock()
	s.writes.RUnlock()
	s.d.Log.Info("alert opened", "alert", sig.Key, "severity", sig.Severity, "title", sig.Title)
	s.d.Host.Publish(row)
	s.d.Host.Opened(ctx, row)
	if mid != nil {
		s.d.Log.Info("alert held by maintenance", "alert", sig.Key, "window", muted)
		return
	}
	s.d.Host.Notify(ctx, row, "opened", now)
}

func withCause(s Signal, cs Cause) Signal {
	if cs.Summary != "" {
		s.Message += " Likely cause: " + cs.Summary + "."
	}
	s.Command, s.Target = cs.Command, &apitypes.AlertTarget{Release: cs.Release}
	return s
}

func (s *Service) org(ctx context.Context, sig Signal) *int64 {
	var org int64
	var err error
	switch {
	case sig.OrgID != 0:
		return &sig.OrgID
	case sig.ProjectID != 0:
		org, err = s.d.Store.AlertProjectOrg(ctx, sig.ProjectID)
	case sig.ServiceID != 0:
		org, err = s.d.Store.AlertServiceOrg(ctx, sig.ServiceID)
	default:
		return nil
	}
	if err != nil {
		s.d.Log.Error("alerts: find the alert's org", "alert", sig.Key, "err", err)
		return nil
	}
	return &org
}

// Settles reports whether an alert of kind settles: its condition
// clearing marks it cleared, and Settle resolves it later (ADR 0097).
func Settles(kind apitypes.AlertKind) bool {
	switch kind {
	case apitypes.AlertUnhealthy, apitypes.AlertUptimeDown, apitypes.AlertCrashLoop, apitypes.AlertServerOffline:
		return true
	default:
		return false
	}
}

// AboutErrors reports whether alerts of kind are about a service's or a
// site's errors, which a channel sends only when it opts in.
func AboutErrors(kind apitypes.AlertKind) bool {
	return kind == apitypes.AlertNewError || kind == apitypes.AlertErrorRegressed || kind == apitypes.AlertErrorSpike
}

// Repeats reports whether an open alert of kind whose target changed is
// another occurrence (ADR 0097): another release or backup failed, or a
// host check found something new (ADR 0109).
func Repeats(kind apitypes.AlertKind) bool {
	return kind == apitypes.AlertDeployFailed || kind == apitypes.AlertBackupFailed || kind == apitypes.AlertHostSecurity
}

type resolveMode int

const (
	resolveCleared resolveMode = iota
	resolveNow
	resolveSettled
)

// Resolve resolves the alert under key, or marks it cleared when its kind
// settles.
func (s *Service) Resolve(ctx context.Context, key string, now time.Time) {
	s.resolve(ctx, key, 0, now, resolveCleared)
}

// ResolveNow resolves the alert under key at once, settling or not.
func (s *Service) ResolveNow(ctx context.Context, key string, now time.Time) {
	s.resolve(ctx, key, 0, now, resolveNow)
}

// ResolveID resolves the alert under key at once if it is still alert
// id, not one opened since.
func (s *Service) ResolveID(ctx context.Context, key string, id int64, now time.Time) {
	s.resolve(ctx, key, id, now, resolveNow)
}

// Settle resolves the cleared alerts that stayed clear for Deps.Settle.
func (s *Service) Settle(ctx context.Context, now time.Time) {
	var keys []string
	var ids []int64
	s.mu.Lock()
	for key, a := range s.open {
		if a.ClearedAt != nil && now.Sub(*a.ClearedAt) >= s.d.Settle {
			keys, ids = append(keys, key), append(ids, a.ID)
		}
	}
	s.mu.Unlock()
	for i, key := range keys {
		s.resolve(ctx, key, ids[i], now, resolveSettled)
	}
}

func (s *Service) resolve(ctx context.Context, key string, id int64, now time.Time, mode resolveMode) {
	release, ok := s.hold(ctx, key)
	if !ok {
		return
	}
	defer release()
	s.writes.RLock()
	s.mu.Lock()
	a, ok := s.open[key]
	if id != 0 && ok && a.ID != id {
		s.mu.Unlock()
		s.writes.RUnlock()
		return
	}
	clearing := ok && mode == resolveCleared && s.d.Settle > 0 && Settles(apitypes.AlertKind(a.Kind))
	if !ok || (clearing && a.ClearedAt != nil) || (mode == resolveSettled && a.ClearedAt == nil) {
		s.mu.Unlock()
		s.writes.RUnlock()
		return
	}
	if !clearing {
		delete(s.causes, key)
	}
	s.mu.Unlock()
	t := now.UTC()
	if clearing {
		err := s.d.Store.ClearAlert(ctx, store.ClearAlertParams{At: &t, ID: a.ID})
		if err != nil {
			s.writes.RUnlock()
			s.d.Log.Error("clear alert", "alert", key, "err", err)
			return
		}
		s.mu.Lock()
		if latest, still := s.open[key]; still {
			a = latest
		}
		a.ClearedAt = &t
		s.open[key] = a
		s.mu.Unlock()
		s.writes.RUnlock()
		s.d.Host.Publish(a)
		return
	}
	if err := s.d.Store.ResolveAlert(ctx, store.ResolveAlertParams{At: &t, ID: a.ID}); err != nil {
		s.writes.RUnlock()
		s.d.Log.Error("resolve alert", "alert", key, "err", err)
		return
	}
	s.mu.Lock()
	if latest, still := s.open[key]; still {
		a = latest
	}
	delete(s.open, key)
	s.mu.Unlock()
	s.writes.RUnlock()
	a.ResolvedAt, a.UpdatedAt = &t, t
	s.d.Log.Info("alert resolved", "alert", key)
	s.d.Host.Publish(a)
	s.d.Host.Resolved(ctx, a)
	s.d.Host.Notify(ctx, a, "resolved", now)
}
