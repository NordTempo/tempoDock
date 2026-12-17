package sitewatch

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Analytics alerts (ADR 0037, phase A2), raised through the alert engine
// (ADR 0020) and so through its notification channels:
//
//   - a new error: the store says which error groups a forwarded batch
//     saw for the first time; each opens an alert, which resolves itself
//     after a day (the group is no longer new). At most a few are open
//     per site, so a broken deploy's flood of new errors is one spike
//     alert and a handful of new ones, not dozens;
//   - an error spike: Forwarded counts each site's errors per minute of
//     their time; a site with many times its usual rate in the last five
//     minutes alerts at once;
//   - a traffic drop: once an hour, on the statistics tick, one query asks
//     the store for every site's page views in the last hour and the same
//     hour of the week before.
//
// Nothing here has a timer: errors are counted and judged as they are
// forwarded, and the statistics tick (which runs anyway) resolves spikes,
// expires new-error alerts and checks traffic once an hour.

// NewErrorKey starts the key of every new-error alert,
// analytics:error:<site>:<group>.
const NewErrorKey = "analytics:error:"

const (
	errorSpikeKey    = "analytics:spike:"
	trafficDropKey   = "analytics:traffic:"
	maxNewErrorAlert = 5
	newErrorFor      = 24 * time.Hour

	errorRateMinutes = 60
	spikeMinutes     = 5
	spikeMin         = 20
	spikeFactor      = 5

	trafficDays         = 7
	trafficMinUsual     = 50
	trafficDropShare    = 0.3
	trafficRecoverShare = 0.6

	trafficCheckAt = 10 * time.Minute
	trafficQuiet   = 70 * time.Minute
)

type alertState struct {
	mu sync.Mutex

	rates map[int64]*errorRate

	checkedHour int64

	changedAt time.Time
}

type errorRate struct {
	counts  [errorRateMinutes]uint32
	minutes [errorRateMinutes]int64
	spiking bool
}

func (r *errorRate) add(m, now int64, n uint32) {
	if m <= now-errorRateMinutes || m > now+1 {
		return
	}
	i := m % errorRateMinutes
	if r.minutes[i] != m {
		r.minutes[i], r.counts[i] = m, 0
	}
	r.counts[i] += n
}

func (r *errorRate) window(now, from, to int64) int64 {
	var n int64
	for i := range r.counts {
		if m := r.minutes[i]; m > now-to && m <= now-from {
			n += int64(r.counts[i])
		}
	}
	return n
}

func (r *errorRate) recent(now int64) (recent, usual int64) {
	recent = r.window(now, 0, spikeMinutes)
	usual = r.window(now, spikeMinutes, errorRateMinutes) * spikeMinutes / (errorRateMinutes - spikeMinutes)
	return recent, usual
}

func spike(recent, usual int64) bool {
	return recent >= spikeMin && recent >= spikeFactor*max(usual, 1)
}

type spooledError struct {
	Time int64          `json:"t"`
	Site int64          `json:"s"`
	Kind analytics.Kind `json:"k"`
}

var errorKind = []byte(`"k":4`)

func (s *Service) written(ctx context.Context, res analytics.WriteResult, lines []byte) {
	t := now()
	for _, ne := range res.NewErrors {
		s.newErrorAlert(ctx, ne, t)
	}
	if !bytes.Contains(lines, errorKind) {
		return
	}
	minute := t.Unix() / 60
	counts := map[[2]int64]uint32{}
	var sites []int64
	for line := range bytes.SplitSeq(lines, []byte{'\n'}) {
		if !bytes.Contains(line, errorKind) {
			continue
		}
		var e spooledError
		if json.Unmarshal(line, &e) != nil || e.Kind != analytics.KindError {
			continue
		}
		counts[[2]int64{e.Site, e.Time / 60_000}]++
		if !slices.Contains(sites, e.Site) {
			sites = append(sites, e.Site)
		}
	}
	aa := &s.alerts
	var spiking []int64
	aa.mu.Lock()
	for k, n := range counts {
		r := aa.rates[k[0]]
		if r == nil {
			if aa.rates == nil {
				aa.rates = map[int64]*errorRate{}
			}
			r = &errorRate{}
			aa.rates[k[0]] = r
		}
		r.add(k[1], minute, n)
	}
	for _, site := range sites {
		r := aa.rates[site]
		if recent, usual := r.recent(minute); !r.spiking && spike(recent, usual) {
			r.spiking = true
			spiking = append(spiking, site)
		}
	}
	snapshot := map[int64][2]int64{}
	for _, site := range spiking {
		recent, usual := aa.rates[site].recent(minute)
		snapshot[site] = [2]int64{recent, usual}
	}
	aa.mu.Unlock()
	for _, site := range spiking {
		n := snapshot[site]
		s.siteAlert(ctx, site, alerts.Signal{Key: errorSpikeKey + strconv.FormatInt(site, 10), Kind: apitypes.AlertErrorSpike,
			Severity: apitypes.SeverityWarning, Title: "Errors spiking on %s",
			Message: fmt.Sprintf("%d errors in the last %d minutes, against about %d usually.", n[0], spikeMinutes, n[1]),
			Command: "dock analytics errors %s", Target: &apitypes.AlertTarget{}}, t)
	}
}

func (s *Service) newErrorAlert(ctx context.Context, ne analytics.NewError, t time.Time) {
	if s.d.Host.Ignored(ctx, ne) {
		return
	}
	prefix := NewErrorKey + strconv.FormatInt(ne.Site, 10) + ":"
	open := s.d.Alerts.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, prefix) })
	if len(open) >= maxNewErrorAlert {
		s.d.Log.Info("analytics: a new error group without an alert; the site has enough open", "site", ne.Site, "group", ne.Group)
		return
	}
	where := ne.Path
	if labels := s.d.Host.ReleaseLabels(ctx, []int64{ne.Release}); labels[ne.Release] != "" {
		where += " (" + labels[ne.Release] + ")"
	}
	s.siteAlert(ctx, ne.Site, alerts.Signal{Key: prefix + ne.Group, Kind: apitypes.AlertNewError, Severity: apitypes.SeverityWarning,
		Title:   "New error on %s: " + shorten(ne.Type+": "+ne.Message, 120),
		Message: "First seen on " + where + ".",
		Command: "dock analytics errors %s " + ne.Group, Target: &apitypes.AlertTarget{ErrorGroup: ne.Group}}, t)
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func (s *Service) siteAlert(ctx context.Context, siteID int64, sig alerts.Signal, t time.Time) {
	site, err := s.d.Store.GetSite(ctx, siteID)
	if err != nil {
		if !store.IsNotFound(err) {
			s.d.Log.Error("analytics alert: read the site", "site", siteID, "err", err)
		}
		return
	}
	env, err := s.d.Store.GetEnvironment(ctx, site.EnvironmentID)
	if err != nil {
		s.d.Log.Error("analytics alert: read the site's environment", "site", siteID, "err", err)
		return
	}
	p, err := s.d.Store.GetProject(ctx, env.ProjectID)
	if err != nil {
		s.d.Log.Error("analytics alert: read the site's project", "site", siteID, "err", err)
		return
	}
	sig.Title, sig.Command = strings.Replace(sig.Title, "%s", site.Name, 1), strings.Replace(sig.Command, "%s", site.Name, 1)
	if sig.Target != nil {
		sig.Target.Site = site.Name
	}
	sig.Project, sig.Environment, sig.ProjectID = p.Name, env.Name, p.ID
	s.d.Alerts.Raise(ctx, sig, t)
}

// ServersChanged notes that the analytics servers changed at t: traffic
// isn't judged for the hours around it, which the change may have cut.
func (s *Service) ServersChanged(t time.Time) {
	aa := &s.alerts
	aa.mu.Lock()
	aa.changedAt = t
	aa.mu.Unlock()
}

// Tick runs with the statistics tick: it resolves spikes that calmed
// down and new-error alerts a day old, and checks traffic once an hour.
func (s *Service) Tick(ctx context.Context, t time.Time) {
	minute := t.Unix() / 60
	aa := &s.alerts
	var calm []int64
	aa.mu.Lock()
	for site, r := range aa.rates {
		recent, usual := r.recent(minute)
		if r.spiking && recent < max(spikeMin/2, 2*usual) {
			r.spiking = false
			calm = append(calm, site)
		}
		if !r.spiking && r.window(minute, 0, errorRateMinutes) == 0 {
			delete(aa.rates, site)
		}
	}
	aa.mu.Unlock()
	for _, site := range calm {
		s.d.Alerts.Resolve(ctx, errorSpikeKey+strconv.FormatInt(site, 10), t)
	}
	old := s.d.Alerts.Find(func(a store.Alert) bool {
		return strings.HasPrefix(a.Key, NewErrorKey) && t.Sub(a.OpenedAt) >= newErrorFor
	})
	for _, a := range old {
		s.d.Alerts.Resolve(ctx, a.Key, t)
	}
	s.checkTraffic(ctx, t)
}

// trafficDue says which hour to judge at t, once: an hour is judged a
// little after it ended, and not when the servers changed shortly before.
func (s *Service) trafficDue(t time.Time) (hour time.Time, ok bool) {
	hour = t.Truncate(time.Hour).Add(-time.Hour)
	if t.Sub(hour) < time.Hour+trafficCheckAt {
		return hour, false
	}
	aa := &s.alerts
	aa.mu.Lock()
	defer aa.mu.Unlock()
	if aa.checkedHour >= hour.UnixMilli() {
		return hour, false
	}
	aa.checkedHour = hour.UnixMilli()
	return hour, t.Sub(aa.changedAt) >= trafficQuiet
}

func (s *Service) checkTraffic(ctx context.Context, t time.Time) {
	hour, ok := s.trafficDue(t)
	if !ok {
		return
	}
	cl := s.d.Host.Client()
	if cl == nil {
		return
	}
	s.d.Go("checking sites' traffic", func() {
		qctx, cancel := context.WithTimeout(s.d.Ctx, time.Minute)
		defer cancel()
		rows, err := cl.Traffic(qctx, analytics.TrafficQuery{Hour: hour.UnixMilli(), Days: trafficDays})
		if err != nil {
			s.d.Log.Warn("analytics: the traffic check couldn't ask the store; it tries the next hour", "err", err)
			return
		}
		s.applyTraffic(qctx, rows, hour, t)
	})
}

// trafficVerdict is what an hour's page views say of a site: it dropped
// (to now, against usual) or it is calm again.
type trafficVerdict struct {
	drop       bool
	now, usual int64
}

// judgeTraffic judges each site in rows and each site with an open drop
// alert (open); a site in between dropping and recovering has no verdict.
func judgeTraffic(rows []analytics.TrafficRow, open []int64) map[int64]trafficVerdict {
	bySite := map[int64]*[trafficDays + 1]int64{}
	for _, r := range rows {
		if r.DaysAgo < 0 || r.DaysAgo > trafficDays {
			continue
		}
		if bySite[r.Site] == nil {
			bySite[r.Site] = &[trafficDays + 1]int64{}
		}
		bySite[r.Site][r.DaysAgo] = r.Pageviews
	}
	for _, site := range open {
		if bySite[site] == nil {
			bySite[site] = &[trafficDays + 1]int64{}
		}
	}
	out := map[int64]trafficVerdict{}
	for site, days := range bySite {
		usual := slices.Clone(days[1:])
		slices.Sort(usual)
		median := usual[len(usual)/2]
		now := days[0]
		switch {
		case median >= trafficMinUsual && float64(now) < trafficDropShare*float64(median):
			out[site] = trafficVerdict{drop: true, now: now, usual: median}
		case median < trafficMinUsual || float64(now) >= trafficRecoverShare*float64(median):
			out[site] = trafficVerdict{now: now, usual: median}
		}
	}
	return out
}

func (s *Service) applyTraffic(ctx context.Context, rows []analytics.TrafficRow, hour, t time.Time) {
	var open []int64
	for _, a := range s.d.Alerts.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, trafficDropKey) }) {
		if site, err := strconv.ParseInt(strings.TrimPrefix(a.Key, trafficDropKey), 10, 64); err == nil {
			open = append(open, site)
		}
	}
	for site, v := range judgeTraffic(rows, open) {
		key := trafficDropKey + strconv.FormatInt(site, 10)
		switch {
		case v.drop && !s.siteServing(ctx, site):
			// Every service of the site is stopped (ADR 0050): no traffic
			// is what was asked for.
			s.d.Alerts.Resolve(ctx, key, t)
		case v.drop:
			s.siteAlert(ctx, site, alerts.Signal{Key: key, Kind: apitypes.AlertTrafficDrop, Severity: apitypes.SeverityWarning,
				Title: "Traffic dropped on %s",
				Message: fmt.Sprintf("%d page views %s to %s UTC, against usually %d that hour; check that the site and its script load.",
					v.now, hour.UTC().Format("15:04"), hour.Add(time.Hour).UTC().Format("15:04"), v.usual),
				Target: &apitypes.AlertTarget{}}, t)
		default:
			s.d.Alerts.Resolve(ctx, key, t)
		}
	}
}

func (s *Service) siteServing(ctx context.Context, siteID int64) bool {
	serving, err := s.d.Store.SiteServing(ctx, siteID)
	if err != nil {
		s.d.Log.Error("analytics alert: read whether the site's services run", "site", siteID, "err", err)
		return true
	}
	return serving
}
