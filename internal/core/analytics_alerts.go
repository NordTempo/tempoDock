package core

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
//   - an error spike: the forwarder counts each site's errors per minute
//     of their time as it forwards them; a site with many times its usual
//     rate in the last five minutes alerts at once;
//   - a traffic drop: once an hour, on the statistics tick, one query asks
//     the store for every site's page views in the last hour and the same
//     hour of the week before.
//
// Nothing here has a timer: errors are counted and judged as they are
// forwarded, and the statistics tick (which runs anyway) resolves spikes,
// expires new-error alerts and checks traffic once an hour.

const (
	newErrorKey      = "analytics:error:"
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

type analyticsAlerts struct {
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

func (c *Core) analyticsWritten(ctx context.Context, res analytics.WriteResult, lines []byte) {
	t := now()
	for _, ne := range res.NewErrors {
		c.newErrorAlert(ctx, ne, t)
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
	aa := &c.analytics.alerts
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
		c.siteAlert(ctx, site, alerts.Signal{Key: errorSpikeKey + strconv.FormatInt(site, 10), Kind: apitypes.AlertErrorSpike,
			Severity: apitypes.SeverityWarning, Title: "Errors spiking on %s",
			Message: fmt.Sprintf("%d errors in the last %d minutes, against about %d usually.", n[0], spikeMinutes, n[1]),
			Command: "dock analytics errors %s", Target: &apitypes.AlertTarget{}}, t)
	}
}

func (c *Core) newErrorAlert(ctx context.Context, ne analytics.NewError, t time.Time) {
	if c.frontendIgnored(ctx, ne) {
		return
	}
	prefix := newErrorKey + strconv.FormatInt(ne.Site, 10) + ":"
	open := c.alerting.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, prefix) })
	if len(open) >= maxNewErrorAlert {
		c.log.Info("analytics: a new error group without an alert; the site has enough open", "site", ne.Site, "group", ne.Group)
		return
	}
	where := ne.Path
	if labels := c.releaseLabels(ctx, []int64{ne.Release}); labels[ne.Release] != "" {
		where += " (" + labels[ne.Release] + ")"
	}
	c.siteAlert(ctx, ne.Site, alerts.Signal{Key: prefix + ne.Group, Kind: apitypes.AlertNewError, Severity: apitypes.SeverityWarning,
		Title:   "New error on %s: " + cutText(ne.Type+": "+ne.Message, 120),
		Message: "First seen on " + where + ".",
		Command: "dock analytics errors %s " + ne.Group, Target: &apitypes.AlertTarget{ErrorGroup: ne.Group}}, t)
}

// frontendIgnored says whether the error group is an ignored issue of
// the site's service. Dock Analytics forgets a group once its errors age
// out and then reports it as new again; the issue remembers.
func (c *Core) frontendIgnored(ctx context.Context, ne analytics.NewError) bool {
	site, err := c.store.GetSite(ctx, ne.Site)
	if err != nil || site.ServiceID == nil {
		return false
	}
	i, err := c.store.GetErrorIssueByFingerprint(ctx, store.GetErrorIssueByFingerprintParams{ServiceID: *site.ServiceID, Fingerprint: frontendPrefix + ne.Group})
	return err == nil && i.IgnoredAt != nil
}

func cutText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func (c *Core) siteAlert(ctx context.Context, siteID int64, s alerts.Signal, t time.Time) {
	site, err := c.store.GetSite(ctx, siteID)
	if err != nil {
		if !store.IsNotFound(err) {
			c.log.Error("analytics alert: read the site", "site", siteID, "err", err)
		}
		return
	}
	env, err := c.store.GetEnvironment(ctx, site.EnvironmentID)
	if err != nil {
		c.log.Error("analytics alert: read the site's environment", "site", siteID, "err", err)
		return
	}
	p, err := c.store.GetProject(ctx, env.ProjectID)
	if err != nil {
		c.log.Error("analytics alert: read the site's project", "site", siteID, "err", err)
		return
	}
	s.Title, s.Command = strings.Replace(s.Title, "%s", site.Name, 1), strings.Replace(s.Command, "%s", site.Name, 1)
	if s.Target != nil {
		s.Target.Site = site.Name
	}
	s.Project, s.Environment, s.ProjectID = p.Name, env.Name, p.ID
	c.alerting.Raise(ctx, s, t)
}

func (c *Core) analyticsServersChanged() {
	aa := &c.analytics.alerts
	aa.mu.Lock()
	aa.changedAt = now()
	aa.mu.Unlock()
}

func (c *Core) analyticsAlertTick(ctx context.Context, t time.Time) {
	minute := t.Unix() / 60
	aa := &c.analytics.alerts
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
		c.alerting.Resolve(ctx, errorSpikeKey+strconv.FormatInt(site, 10), t)
	}
	old := c.alerting.Find(func(a store.Alert) bool {
		return strings.HasPrefix(a.Key, newErrorKey) && t.Sub(a.OpenedAt) >= newErrorFor
	})
	for _, a := range old {
		c.alerting.Resolve(ctx, a.Key, t)
	}
	c.checkTraffic(ctx, t)
}

func (c *Core) checkTraffic(ctx context.Context, t time.Time) {
	hour := t.Truncate(time.Hour).Add(-time.Hour)
	if t.Sub(hour) < time.Hour+trafficCheckAt {
		return
	}
	aa := &c.analytics.alerts
	aa.mu.Lock()
	if aa.checkedHour >= hour.UnixMilli() {
		aa.mu.Unlock()
		return
	}
	aa.checkedHour = hour.UnixMilli()
	settled := t.Sub(aa.changedAt) >= trafficQuiet
	aa.mu.Unlock()
	cl, _ := c.analyticsClient()
	if cl == nil || !settled {
		return
	}
	c.goCounted("checking sites' traffic", func() {
		qctx, cancel := context.WithTimeout(c.ctx, time.Minute)
		defer cancel()
		rows, err := cl.Traffic(qctx, analytics.TrafficQuery{Hour: hour.UnixMilli(), Days: trafficDays})
		if err != nil {
			c.log.Warn("analytics: the traffic check couldn't ask the store; it tries the next hour", "err", err)
			return
		}
		c.judgeTraffic(qctx, rows, hour, t)
	})
}

func (c *Core) judgeTraffic(ctx context.Context, rows []analytics.TrafficRow, hour, t time.Time) {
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

	for _, a := range c.alerting.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, trafficDropKey) }) {
		if site, err := strconv.ParseInt(strings.TrimPrefix(a.Key, trafficDropKey), 10, 64); err == nil && bySite[site] == nil {
			bySite[site] = &[trafficDays + 1]int64{}
		}
	}
	for site, days := range bySite {
		usual := slices.Clone(days[1:])
		slices.Sort(usual)
		median := usual[len(usual)/2]
		key := trafficDropKey + strconv.FormatInt(site, 10)
		now := days[0]
		dropped := median >= trafficMinUsual && float64(now) < trafficDropShare*float64(median)
		switch {
		case dropped && !c.siteServing(ctx, site):
			// Every service of the site is stopped (ADR 0050): no traffic
			// is what was asked for.
			c.alerting.Resolve(ctx, key, t)
		case dropped:
			c.siteAlert(ctx, site, alerts.Signal{Key: key, Kind: apitypes.AlertTrafficDrop, Severity: apitypes.SeverityWarning,
				Title: "Traffic dropped on %s",
				Message: fmt.Sprintf("%d page views %s to %s UTC, against usually %d that hour; check that the site and its script load.",
					now, hour.UTC().Format("15:04"), hour.Add(time.Hour).UTC().Format("15:04"), median),
				Target: &apitypes.AlertTarget{}}, t)
		case median < trafficMinUsual || float64(now) >= trafficRecoverShare*float64(median):
			c.alerting.Resolve(ctx, key, t)
		}
	}
}

func (c *Core) siteServing(ctx context.Context, siteID int64) bool {
	serving, err := c.store.SiteServing(ctx, siteID)
	if err != nil {
		c.log.Error("analytics alert: read whether the site's services run", "site", siteID, "err", err)
		return true
	}
	return serving
}
