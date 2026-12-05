package core

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// releasesCompared is how many of a site's latest releases its Releases
// table compares: a before and an after each, in one store request.
const releasesCompared = analytics.MaxWindows / 2

// releaseWindow is the longest a release's after (and before) runs: the
// time an effect shows in, without the next weeks' seasons in it.
const releaseWindow = 7 * 24 * time.Hour

// What a verdict needs: sessions on both sides, LCP samples on both,
// and a change past chance (two-proportion z) and big enough to matter.
const (
	verdictSessions   = 30
	verdictLCPSamples = 30
	verdictZ          = 2.58 // 99%: four numbers per release, few false alarms
	verdictBounce     = 0.03 // points
	verdictGoal       = 0.10 // of the goal rate before
	verdictLCPRatio   = 1.2
	verdictLCPMs      = 200
)

// SiteReleases compares the time after each of the latest releases of a
// site's service with as long a time before it (ADR 0119): visitors,
// bounce rate, goal rate and LCP, with a verdict. One query for the
// releases, one for the goals, one for a move, one store request for
// every window. Releases from before the site moved to its service aren't
// compared: its visits then were another service's. An
// unreachable store gives the releases without numbers and StoreOnline
// false.
func (c *Core) SiteReleases(ctx context.Context, a Actor, project, name string) (apitypes.SiteReleases, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteReleases{}, err
	}
	out := apitypes.SiteReleases{Site: s.site.Name, Environment: s.env.Name, Releases: []apitypes.SiteRelease{}}
	if s.site.ServiceID != nil {
		if svc, err := c.store.GetService(ctx, *s.site.ServiceID); err == nil {
			out.Service = svc.Name
		}
	}
	if s.site.ServiceID == nil {
		return out, nil
	}
	rows, err := c.store.ListSiteReleases(ctx, store.ListSiteReleasesParams{ServiceID: *s.site.ServiceID, Max: releasesCompared})
	if err != nil {
		return out, err
	}
	goals, err := c.store.ListSiteGoals(ctx, s.site.ID)
	if err != nil {
		return out, err
	}
	out.Goals = len(goals) > 0
	specs := make([]analytics.GoalSpec, len(goals))
	for i, g := range goals {
		specs[i] = analytics.GoalSpec{Kind: analytics.GoalKind(g.Kind), Match: g.Match}
	}
	t := now()
	moved, err := c.siteMovedAt(ctx, s.site.ID, rows, t)
	if err != nil {
		return out, err
	}
	windows := make([]analytics.Window, 0, 2*len(rows))
	for i, r := range rows {
		at := *r.FinishedAt
		// The site counted another service's visits before it moved here:
		// releases from then aren't compared, later ones look back no
		// further than the move.
		if !at.After(moved) {
			break
		}
		end := at.Add(releaseWindow)
		if !moved.IsZero() {
			end = at.Add(min(releaseWindow, at.Sub(moved)))
		}
		if t.Before(end) {
			end = t
		}
		if i > 0 && rows[i-1].FinishedAt.Before(end) {
			end = *rows[i-1].FinishedAt
		}
		// A window is at least a millisecond: the store refuses empty ones.
		length := max(end.Sub(at), time.Millisecond)
		out.Releases = append(out.Releases, apitypes.SiteRelease{
			Number: r.Number, Source: r.Source, Commit: r.CommitSha, Message: firstLine(r.CommitMessage), At: at,
			Active: r.Status == string(apitypes.ReleaseActive), WindowMS: length.Milliseconds(),
			Verdict: "early", Changes: []apitypes.ReleaseChange{},
		})
		windows = append(windows,
			analytics.Window{From: at.Add(-length).UnixMilli(), To: at.UnixMilli()},
			analytics.Window{From: at.UnixMilli(), To: at.Add(length).UnixMilli()})
	}
	if len(windows) == 0 {
		out.StoreOnline = true
		return out, nil
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	stats, err := cl.Compare(ctx, analytics.CompareQuery{Site: s.site.ID, Windows: windows, Goals: specs})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	// A store older than Compare answers nothing: no numbers, all early.
	if len(stats) != len(windows) {
		return out, nil
	}
	for i := range out.Releases {
		r := &out.Releases[i]
		before, after := stats[2*i], stats[2*i+1]
		r.Before, r.After = releaseCounts(before), releaseCounts(after)
		r.Verdict, r.Changes = releaseVerdict(before, after, out.Goals)
	}
	return out, nil
}

// siteMovedAt is when the site last moved to another service within the
// releases' windows, or the zero time when it didn't.
func (c *Core) siteMovedAt(ctx context.Context, site int64, rows []store.ListSiteReleasesRow, t time.Time) (time.Time, error) {
	if len(rows) == 0 {
		return time.Time{}, nil
	}
	markers, err := c.store.ListSiteMarkers(ctx, store.ListSiteMarkersParams{SiteID: site, FromAt: rows[len(rows)-1].FinishedAt.Add(-releaseWindow), ToAt: t})
	if err != nil {
		return time.Time{}, err
	}
	var moved time.Time
	for _, m := range markers {
		if m.Kind == "moved" {
			moved = m.At
		}
	}
	return moved, nil
}

// releaseCounts are a window's numbers as rates.
func releaseCounts(w analytics.WindowStats) apitypes.ReleaseCounts {
	out := apitypes.ReleaseCounts{Visitors: w.Visitors, Sessions: w.Sessions, LCPMs: w.LCP, LCPSamples: w.LCPSamples}
	if w.Sessions > 0 {
		out.BounceRate = float64(w.Bounced) / float64(w.Sessions)
	}
	if w.Visitors > 0 {
		out.GoalRate = min(1, float64(w.Converted)/float64(w.Visitors))
	}
	return out
}

// releaseVerdict weighs a release's after against its before: each number
// whose change is past chance and big enough is a change, and the
// verdict is which way they go. Too few sessions on either side is
// early.
func releaseVerdict(before, after analytics.WindowStats, goals bool) (string, []apitypes.ReleaseChange) {
	if before.Sessions < verdictSessions || after.Sessions < verdictSessions {
		return "early", []apitypes.ReleaseChange{}
	}
	var worse, better []apitypes.ReleaseChange
	add := func(metric string, isWorse bool) {
		if isWorse {
			worse = append(worse, apitypes.ReleaseChange{Metric: metric, Worse: true})
		} else {
			better = append(better, apitypes.ReleaseChange{Metric: metric})
		}
	}
	// More bounces is worse.
	if z, d := proportionZ(before.Bounced, before.Sessions, after.Bounced, after.Sessions); math.Abs(z) >= verdictZ && math.Abs(d) >= verdictBounce {
		add("bounce_rate", d > 0)
	}
	// Fewer visitors reaching a goal is worse.
	if goals {
		conv := func(w analytics.WindowStats) int64 { return min(w.Converted, w.Visitors) }
		z, d := proportionZ(conv(before), before.Visitors, conv(after), after.Visitors)
		rate := float64(conv(before)) / float64(max(before.Visitors, 1))
		if math.Abs(z) >= verdictZ && math.Abs(d) >= verdictGoal*rate {
			add("goal_rate", d < 0)
		}
	}
	// A slower paint is worse: by a fifth and 200 ms at least.
	if before.LCPSamples >= verdictLCPSamples && after.LCPSamples >= verdictLCPSamples && before.LCP > 0 && after.LCP > 0 {
		hi, lo := max(before.LCP, after.LCP), min(before.LCP, after.LCP)
		if hi/lo >= verdictLCPRatio && hi-lo >= verdictLCPMs {
			add("lcp", after.LCP > before.LCP)
		}
	}
	changes := append(append([]apitypes.ReleaseChange{}, worse...), better...)
	switch {
	case len(worse) > 0 && len(better) > 0:
		return "mixed", changes
	case len(worse) > 0:
		return "worse", changes
	case len(better) > 0:
		return "better", changes
	}
	return "same", changes
}

// proportionZ is the two-proportion z statistic of x1/n1 against x2/n2,
// and the difference x2/n2 - x1/n1; z is 0 when it can't be told.
func proportionZ(x1, n1, x2, n2 int64) (z, diff float64) {
	if n1 <= 0 || n2 <= 0 {
		return 0, 0
	}
	p1, p2 := float64(x1)/float64(n1), float64(x2)/float64(n2)
	p := float64(x1+x2) / float64(n1+n2)
	se := math.Sqrt(p * (1 - p) * (1/float64(n1) + 1/float64(n2)))
	if se == 0 {
		return 0, p2 - p1
	}
	return (p2 - p1) / se, p2 - p1
}

// siteOutages are the downs of the site's service's uptime checks that
// overlap [from, to) (Unix ms), oldest first: the chart's bands, at most
// 100, every current one kept. Before the site's latest move (moved, or
// the zero time) its service was another: no outages then, and one going
// on at the move starts there. A failed read only leaves the bands out,
// not the stats.
func (c *Core) siteOutages(ctx context.Context, site store.Site, from, to int64, moved time.Time) []apitypes.SiteOutage {
	out := []apitypes.SiteOutage{}
	if !moved.IsZero() {
		from = max(from, moved.UnixMilli())
	}
	if site.ServiceID == nil || from >= to {
		return out
	}
	f := time.UnixMilli(from).UTC()
	downs, err := c.store.ListSiteDowns(ctx, store.ListSiteDownsParams{ServiceID: site.ServiceID, FromAt: &f, ToAt: time.UnixMilli(to).UTC()})
	if err != nil {
		c.log.Warn("reading a site's outages", "site", site.ID, "err", err)
		return out
	}
	for _, d := range downs {
		o := apitypes.SiteOutage{From: d.StartedAt, To: d.EndedAt}
		if o.From.Before(moved) {
			o.From = moved
		}
		out = append(out, o)
	}
	slices.SortFunc(out, func(a, b apitypes.SiteOutage) int { return a.From.Compare(b.From) })
	return out
}

// siteMovedSince is when the site last moved to its service, if after
// from, or the zero time.
func (c *Core) siteMovedSince(ctx context.Context, site int64, from time.Time) (time.Time, error) {
	ms, err := c.store.ListSiteMarkers(ctx, store.ListSiteMarkersParams{SiteID: site, FromAt: from, ToAt: now().Add(time.Millisecond)})
	var moved time.Time
	for _, m := range ms {
		if m.Kind == "moved" {
			moved = m.At
		}
	}
	return moved, err
}

// maxUnixMs is the last millisecond of year 9999, the latest bound a
// range may have.
const maxUnixMs = 253402300799999

// calendarSpan is the longest range SiteCalendar marks: the picker's two
// months, with room.
const calendarSpan = 100 * 24 * time.Hour

// SiteCalendar returns the releases of a site's service that went live
// in [from, to) (Unix ms, at most calendarSpan) and the outages of its
// uptime checks there, for the date picker's calendar, and the latest
// releases, for its release ranges. Releases and outages from before the
// site moved to its service are left out.
func (c *Core) SiteCalendar(ctx context.Context, a Actor, project, name string, from, to int64) (apitypes.SiteCalendar, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteCalendar{}, err
	}
	// Bounds before 1970 or past year 9999 are refused before subtracting:
	// far apart, the difference would overflow.
	if from < 0 || to > maxUnixMs || to <= from || to-from > calendarSpan.Milliseconds() {
		return apitypes.SiteCalendar{}, invalid("the calendar's range must be from before to, at most %d days", int(calendarSpan.Hours()/24))
	}
	out := apitypes.SiteCalendar{Releases: []apitypes.CalendarRelease{}, Outages: []apitypes.SiteOutage{}, Latest: []apitypes.CalendarRelease{}}
	if s.site.ServiceID == nil {
		return out, nil
	}
	f, t := time.UnixMilli(from).UTC(), time.UnixMilli(to).UTC()
	latest, err := c.store.ListSiteReleases(ctx, store.ListSiteReleasesParams{ServiceID: *s.site.ServiceID, Max: 3})
	if err != nil {
		return out, err
	}
	// The move is looked for back to the oldest release offered too.
	since := f
	if len(latest) > 0 && latest[len(latest)-1].FinishedAt.Before(since) {
		since = *latest[len(latest)-1].FinishedAt
	}
	moved, err := c.siteMovedSince(ctx, s.site.ID, since)
	if err != nil {
		return out, err
	}
	for _, r := range latest {
		if r.FinishedAt.After(moved) {
			out.Latest = append(out.Latest, apitypes.CalendarRelease{Number: r.Number, At: *r.FinishedAt})
		}
	}
	if moved.After(f) {
		f = moved
	}
	rows, err := c.store.ListSiteDeploys(ctx, store.ListSiteDeploysParams{ServiceID: *s.site.ServiceID, FromAt: &f, ToAt: &t})
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		if r.FinishedAt != nil {
			out.Releases = append(out.Releases, apitypes.CalendarRelease{Number: r.Number, At: *r.FinishedAt})
		}
	}
	out.Outages = c.siteOutages(ctx, s.site, from, to, moved)
	return out, nil
}
