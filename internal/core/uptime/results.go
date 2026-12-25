package uptime

import (
	"context"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Checks are t's checks with their results: state, last probe,
// percentages, the last day's strip, incidents and history. Seven
// queries however many checks.
func (s *Service) Checks(ctx context.Context, t scope.Service, operator bool) ([]apitypes.UptimeCheck, error) {
	rows, err := s.d.Store.ListServiceUptimeChecks(ctx, t.Svc.ID)
	if err != nil || len(rows) == 0 {
		return []apitypes.UptimeCheck{}, err
	}
	n := time.Now()
	day, week, month := n.Unix()-KeepMinute, n.Unix()-7*24*3600, n.Unix()-keepHour
	totals, err := s.d.Store.UptimeTotals(ctx, store.UptimeTotalsParams{
		ServiceID: t.Svc.ID, SinceDay: day, SinceWeek: week, SinceMonth: month, MinuteFrom: s.MinuteFrom(n),
	})
	if err != nil {
		return nil, err
	}
	series, err := s.d.Store.UptimeSeries(ctx, store.UptimeSeriesParams{ServiceID: t.Svc.ID, Since: seriesStart(n)})
	if err != nil {
		return nil, err
	}
	incidents, err := s.d.Store.ListUptimeIncidents(ctx, store.ListUptimeIncidentsParams{ServiceID: t.Svc.ID, PerCheck: keptIncidents})
	if err != nil {
		return nil, err
	}
	events, err := s.d.Store.ListUptimeEvents(ctx, store.ListUptimeEventsParams{ServiceID: t.Svc.ID, PerCheck: keptHistory})
	if err != nil {
		return nil, err
	}
	return s.results(ctx, rows, t.Env.ServerID, operator, n, history{totals, series, incidents, events})
}

type history struct {
	totals    []store.UptimeTotalsRow
	series    []store.UptimeSeriesRow
	incidents []store.ListUptimeIncidentsRow
	events    []store.UptimeEvent
}

func (s *Service) results(ctx context.Context, rows []store.UptimeCheck, envServer int64, operator bool, n time.Time, h history) ([]apitypes.UptimeCheck, error) {
	totals, rowSeries, incidents := h.totals, h.series, h.incidents
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	sorted.By(incidents, func(x, y store.ListUptimeIncidentsRow) int { return int(y.ID - x.ID) })
	sorted.By(h.events, func(x, y store.UptimeEvent) int { return y.StartedAt.Compare(x.StartedAt) })
	label := s.d.Host.ServerLabel
	out := make([]apitypes.UptimeCheck, 0, len(rows))
	for _, r := range rows {
		uc := s.view(r, envServer, servers, operator)
		if i := slices.IndexFunc(totals, func(t store.UptimeTotalsRow) bool { return t.CheckID == r.ID }); i >= 0 {
			t := totals[i]
			uc.Uptime24h, uc.Uptime7d, uc.Uptime30d = percent(t.UpDay, t.TotalDay), percent(t.UpWeek, t.TotalWeek), percent(t.UpMonth, t.TotalMonth)
		}
		uc.Series = series(func(yield func(store.UptimeSeriesRow) bool) {
			for _, s := range rowSeries {
				if s.CheckID == r.ID && !yield(s) {
					return
				}
			}
		}, n)
		key := Key(r.ID)
		for _, in := range incidents {
			if in.Key == key {
				uc.Incidents = append(uc.Incidents, apitypes.UptimeIncident{AlertID: in.ID, Message: in.Message, OpenedAt: in.OpenedAt, ResolvedAt: in.ResolvedAt})
			}
		}
		for _, e := range h.events {
			if e.CheckID != r.ID {
				continue
			}
			ev := apitypes.UptimeEvent{Kind: apitypes.UptimeEventKind(e.Kind), StartedAt: e.StartedAt, EndedAt: e.EndedAt, Count: int(e.Count),
				Error: e.Error, Server: label(e.Server, operator)}
			if e.Other != "" {
				ev.Other = label(e.Other, operator)
			}
			uc.History = append(uc.History, ev)
		}
		out = append(out, uc)
	}
	return out, nil
}

func (s *Service) view(r store.UptimeCheck, envServer int64, servers []store.Server, operator bool) apitypes.UptimeCheck {
	out := apitypes.UptimeCheck{
		ID: r.ID, URL: r.Url, ExpectStatus: expectStatusString(r.ExpectStatus),
		IntervalSeconds: int(r.IntervalS), TimeoutSeconds: int(r.TimeoutMs / 1000),
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, Auto: r.Auto, State: apitypes.UptimeUnknown,
		FailuresBeforeDown: int(r.Failures), RetrySeconds: int(r.RetryS), SlowMs: int(r.SlowMs), ConfirmElsewhere: r.Confirm,
		Incidents: []apitypes.UptimeIncident{}, History: []apitypes.UptimeEvent{},
	}
	s.mu.Lock()
	st := s.checks[r.ID]
	protected := st != nil && st.protected
	s.mu.Unlock()
	label := s.d.Host.ServerLabel
	prober := s.prober(servers, r.ID, envServer, protected)
	out.Server = label(prober.Name, operator)
	switch other, ok := s.confirmer(servers, r.ID, envServer, protected, prober.Name); {
	case protected:
		out.ConfirmUnavailable = "its domain is behind a password or a Dock login, so only the control plane probes it"
	case !ok:
		out.ConfirmUnavailable = "there is no other server to probe from"
	case r.Confirm:
		out.ConfirmFrom = label(other.Name, operator)
	}
	out.State, out.LastProbe = s.Status(r.ID)
	if out.LastProbe != nil {
		p := *out.LastProbe
		p.Server = label(p.Server, operator)
		out.LastProbe = &p
	}
	return out
}

func percent(up, total int64) *float64 {
	if total <= 0 {
		return nil
	}
	p := 100 * float64(up) / float64(total)
	return &p
}

func seriesStart(now time.Time) int64 {
	cur := now.Unix() - now.Unix()%bucket
	return cur - (KeepMinute/bucket-1)*bucket
}

func series(rows func(yield func(store.UptimeSeriesRow) bool), now time.Time) []apitypes.UptimeBucket {
	start := seriesStart(now)
	out := make([]apitypes.UptimeBucket, KeepMinute/bucket)
	for i := range out {
		out[i].At = time.Unix(start+int64(i)*bucket, 0).UTC()
	}
	if rows == nil {
		return out
	}
	for r := range rows {
		if i := (r.Bucket - start) / bucket; i >= 0 && int(i) < len(out) {
			out[i].Up, out[i].Total = int(r.Up), int(r.Total)
		}
	}
	return out
}

// MinuteFrom is where minute rows start counting toward totals: the end
// of the hours rolled up so far.
func (s *Service) MinuteFrom(now time.Time) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rolledTo > 0 {
		return s.rolledTo
	}
	from := now.Unix() - KeepMinute
	return from - from%Hour + Hour
}

// DayFrom is where hour rows start counting toward day totals: the end
// of the days rolled up so far.
func (s *Service) DayFrom(now time.Time) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dayRolledTo > 0 {
		return s.dayRolledTo
	}
	return firstWholeDay(now)
}

func firstWholeDay(now time.Time) int64 {
	oldest := now.Unix() - keepHour
	return oldest - oldest%Day + Day
}

// ServiceUptimes are a project's services' uptime summaries, by service
// ID, for those with checks.
func (s *Service) ServiceUptimes(ctx context.Context, projectID int64) (map[int64]*apitypes.ServiceUptime, error) {
	rows, err := s.d.Store.UptimeProjectSummary(ctx, store.UptimeProjectSummaryParams{ProjectID: projectID, Since: time.Now().Unix() - KeepMinute})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	type sums struct{ up, total int64 }
	out := map[int64]*apitypes.ServiceUptime{}
	totals := map[int64]sums{}
	for _, r := range rows {
		su := out[r.ServiceID]
		if su == nil {
			su = &apitypes.ServiceUptime{State: apitypes.UptimeUnknown}
			out[r.ServiceID] = su
		}
		su.Checks++
		t := totals[r.ServiceID]
		totals[r.ServiceID] = sums{t.up + r.Up, t.total + r.Total}
		state, _ := s.Status(r.ID)
		switch {
		case state == apitypes.UptimeDown:
			su.State = apitypes.UptimeDown
		case state == apitypes.UptimeUp && su.State != apitypes.UptimeDown:
			su.State = apitypes.UptimeUp
		}
	}
	for id, t := range totals {
		out[id].Uptime24h = percent(t.up, t.total)
	}
	return out, nil
}
