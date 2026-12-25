package errorissues

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/sitewatch"
	"github.com/NordTempo/tempoDock/internal/store"
)

const (
	alertKey = "errors:"

	alertsPerService = 3
)

func (s *Service) issueAlert(ctx context.Context, ev issueEvent, now time.Time) {
	i := ev.issue
	where := serviceKey(ev.target) + ": " + CutText(i.Title, 120)
	sig := issueSignal(ev, "new")
	sig.Kind, sig.Title, sig.Message, sig.Target.Release = apitypes.AlertNewError, "New error in "+where, "First seen "+inRelease(i.FirstRelease)+".", i.FirstRelease
	if ev.kind == issueRegressed {
		sig = issueSignal(ev, "regressed")
		sig.Kind, sig.Title, sig.Target.Release = apitypes.AlertErrorRegressed, "Error back in "+where, i.LastRelease
		sig.Message = "It was resolved, and was seen again " + inRelease(i.LastRelease) + "."
		if ev.wasIgnored {
			sig.Message = "It was ignored for a while, and was seen again " + inRelease(i.LastRelease) + "."
		}
	}
	s.raiseIssueAlert(ctx, sig, i, now)
}

// spikeAlert raises the spike alert of a busy issue that spikes, unless
// it is open already or its service has as many error alerts open as it
// may: endSpikeAlerts resolves it when the spike ends. An issue ignored
// until it spikes comes back first, if the spike began after it was
// ignored; one Dock hid itself, whenever it spikes. It does so without an
// alert too.
func (s *Service) spikeAlert(ctx context.Context, ev issueEvent, now time.Time) {
	sig := issueSignal(ev, "spike")
	if _, open := s.d.Alerts.Open(sig.Key); open || ev.issue.IgnoredAt == nil && s.serviceAlertsFull(ev.issue.ServiceID) {
		return
	}
	spike, err := s.issueSpike(ctx, ev.issue, ev.issue.IgnoredBy == byDock, now)
	if err != nil || spike == nil {
		if err != nil {
			s.d.Log.Warn("errors: read an issue's counts", "issue", ev.issue.ID, "err", err)
		}
		return
	}
	if ev.issue.IgnoredAt != nil {
		if ev.issue.IgnoredBy != byDock && !spike.Since.After(*ev.issue.IgnoredAt) {
			return
		}
		if err := s.d.Store.ReopenErrorIssue(ctx, ev.issue.ID); err != nil {
			s.d.Log.Warn("errors: reopen an issue ignored until it spiked", "issue", ev.issue.ID, "err", err)
			return
		}
	}
	sig.Kind = apitypes.AlertErrorSpike
	sig.Title = "Error spiking in " + serviceKey(ev.target) + ": " + CutText(ev.issue.Title, 120)
	sig.Message = "Since " + spike.Since.Format("15:04") + " UTC, against " + perHour(spike.Usual) + " usually."
	s.raiseIssueAlert(ctx, sig, ev.issue, now)
}

// endSpikeAlerts resolves the spike alerts of issues no longer spiking,
// once an hour (again on the next tick if a read failed): within an hour
// counts only grow, so a spike can't end.
func (s *Service) endSpikeAlerts(ctx context.Context, now time.Time) {
	hour := now.Truncate(time.Hour).Unix()
	if s.spikesChecked.Load() == hour {
		return
	}
	checked := true
	open := s.d.Alerts.Find(func(a store.Alert) bool {
		return a.Kind == string(apitypes.AlertErrorSpike) && strings.HasPrefix(a.Key, alertKey)
	})
	for _, a := range open {
		_, id, _ := strings.Cut(strings.TrimPrefix(a.Key, alertKey), ":spike:")
		issue, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			continue
		}
		r, err := s.d.Store.GetErrorIssue(ctx, issue)
		var spike *apitypes.ErrorSpike
		switch {
		case err == nil && spikesAsOpen(issueState(r.ErrorIssue, now)):
			if spike, err = s.issueSpike(ctx, r.ErrorIssue, true, now); err != nil {
				s.d.Log.Warn("errors: read an issue's counts", "issue", issue, "err", err)
				checked = false
				continue
			}
		case err != nil && !store.IsNotFound(err):
			s.d.Log.Warn("errors: read a spiking issue", "issue", issue, "err", err)
			checked = false
			continue
		}
		if spike == nil {
			s.d.Alerts.Resolve(ctx, a.Key, now)
		}
	}
	if checked {
		s.spikesChecked.Store(hour)
	}
}

// spikesAsOpen says whether an issue in state st keeps its spike alert: a
// new one has it when Dock had hidden it.
func spikesAsOpen(st apitypes.ErrorState) bool {
	return st == apitypes.ErrorOngoing || st == apitypes.ErrorNew
}

// issueSpike is issue i's spike at t from its kept hourly counts, nil when
// it doesn't spike. With young it may from its first hour, like one Dock
// hid itself: nobody was told it is new.
func (s *Service) issueSpike(ctx context.Context, i store.ErrorIssue, young bool, t time.Time) (*apitypes.ErrorSpike, error) {
	from, before := UsualWindow(t)
	counts, err := s.d.Store.ListErrorIssueCounts(ctx, store.ListErrorIssueCountsParams{IssueID: i.ID, Hour: from})
	if err != nil {
		return nil, err
	}
	since := trendStart(t)
	trend := make([]int64, TrendHours)
	var week int64
	for _, n := range counts {
		if n.Hour < before {
			week += n.Count
		}
		addTrend(trend, since, n.Hour, n.Count)
	}
	if young {
		return spikeIn(trend, week, i.FirstSeen, t), nil
	}
	return errorSpike(trend, week, i.FirstSeen, t), nil
}

func perHour(usual float64) string {
	if usual < 1 {
		return "less than 1 an hour"
	}
	return "about " + strconv.FormatFloat(math.Round(usual), 'f', 0, 64) + " an hour"
}

func serviceKey(t store.GetErrorTargetRow) string {
	return t.Project + "/" + t.Environment + "/" + t.Service
}

// issueSignal is the alert about ev's issue under errors:<service>:<what>:<issue>.
func issueSignal(ev issueEvent, what string) alerts.Signal {
	t, i := ev.target, ev.issue
	return alerts.Signal{
		Severity: apitypes.SeverityWarning,
		Key:      alertKey + strconv.FormatInt(i.ServiceID, 10) + ":" + what + ":" + strconv.FormatInt(i.ID, 10),
		Command:  "dock errors show " + strconv.FormatInt(i.ID, 10),
		Target:   &apitypes.AlertTarget{ErrorIssue: i.ID},
		Project:  t.Project, Environment: t.Environment, Service: t.Service, ProjectID: t.ProjectID, ServiceID: i.ServiceID,
	}
}

// raiseIssueAlert raises sig unless its service has alertsPerService
// alerts about issues open already.
func (s *Service) raiseIssueAlert(ctx context.Context, sig alerts.Signal, i store.ErrorIssue, now time.Time) {
	if s.serviceAlertsFull(i.ServiceID) {
		s.d.Log.Info("errors: an issue without an alert; its service has enough open", "issue", i.ID, "service", i.ServiceID)
		return
	}
	s.d.Alerts.Raise(ctx, sig, now)
}

// serviceAlertsFull says whether service has alertsPerService error
// alerts open, so no more are raised.
func (s *Service) serviceAlertsFull(service int64) bool {
	prefix := alertKey + strconv.FormatInt(service, 10) + ":"
	return len(s.d.Alerts.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, prefix) })) >= alertsPerService
}

func inRelease(n int64) string {
	if n == 0 {
		return "with no release running"
	}
	return "in release " + strconv.FormatInt(n, 10)
}

func (s *Service) expireAlerts(ctx context.Context, now time.Time) {
	old := s.d.Alerts.Find(func(a store.Alert) bool {
		return strings.HasPrefix(a.Key, alertKey) && a.Kind != string(apitypes.AlertErrorSpike) && now.Sub(a.OpenedAt) >= NewFor
	})
	for _, a := range old {
		s.d.Alerts.Resolve(ctx, a.Key, now)
	}
}

// ResolveAlerts resolves the alerts about issue i, in the environment
// named env: its own, and for a browser error the site's alert about its
// group.
func (s *Service) ResolveAlerts(ctx context.Context, i store.ErrorIssue, env string, now time.Time) {
	prefix := alertKey + strconv.FormatInt(i.ServiceID, 10) + ":"
	id := ":" + strconv.FormatInt(i.ID, 10)
	for _, kind := range []string{"new", "regressed", "spike"} {
		s.d.Alerts.Resolve(ctx, prefix+kind+id, now)
	}
	group, ok := strings.CutPrefix(i.Fingerprint, frontendPrefix)
	if !ok {
		return
	}
	site := s.d.Alerts.Find(func(a store.Alert) bool {
		return strings.HasPrefix(a.Key, sitewatch.NewErrorKey) && strings.HasSuffix(a.Key, ":"+group) && a.ProjectID != nil && *a.ProjectID == i.ProjectID && a.Environment == env
	})
	for _, a := range site {
		s.d.Alerts.Resolve(ctx, a.Key, now)
	}
}
