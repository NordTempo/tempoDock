package sites

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

const releasesCompared = analytics.MaxWindows / 2

const releaseWindow = 7 * 24 * time.Hour

const (
	verdictSessions   = 30
	verdictLCPSamples = 30
	verdictZ          = 2.58
	verdictBounce     = 0.03
	verdictGoal       = 0.10
	verdictLCPRatio   = 1.2
	verdictLCPMs      = 200
)

// Releases compares the time after each of the latest releases of a
// site's service with as long a time before it (ADR 0119): visitors,
// bounce rate, goal rate and LCP, with a verdict. One query for the
// releases, one for the goals, one for a move, one store request for
// every window. Releases from before the site moved to its service aren't
// compared: its visits then were another service's. An
// unreachable store gives the releases without numbers and StoreOnline
// false.
func (s *Service) Releases(ctx context.Context, site Site) (apitypes.SiteReleases, error) {
	out := apitypes.SiteReleases{Site: site.Row.Name, Environment: site.Env.Name, Releases: []apitypes.SiteRelease{}}
	if site.Row.ServiceID != nil {
		if svc, err := s.d.Store.GetService(ctx, *site.Row.ServiceID); err == nil {
			out.Service = svc.Name
		}
	}
	if site.Row.ServiceID == nil {
		return out, nil
	}
	rows, err := s.d.Store.ListSiteReleases(ctx, store.ListSiteReleasesParams{ServiceID: *site.Row.ServiceID, Max: releasesCompared})
	if err != nil {
		return out, err
	}
	goals, err := s.d.Store.ListSiteGoals(ctx, site.Row.ID)
	if err != nil {
		return out, err
	}
	out.Goals = len(goals) > 0
	specs := make([]analytics.GoalSpec, len(goals))
	for i, g := range goals {
		specs[i] = analytics.GoalSpec{Kind: analytics.GoalKind(g.Kind), Match: g.Match}
	}
	t := now()
	moved, err := s.moved(ctx, site.Row.ID)
	if err != nil {
		return out, err
	}
	windows := make([]analytics.Window, 0, 2*len(rows))
	for i, r := range rows {
		at := *r.FinishedAt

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

		length := max(end.Sub(at), time.Millisecond)
		out.Releases = append(out.Releases, apitypes.SiteRelease{
			Number: r.Number, Source: r.Source, Commit: r.CommitSha, Message: commitLine(r.CommitMessage), At: at,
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
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	stats, err := cl.Compare(ctx, analytics.CompareQuery{Site: site.Row.ID, Windows: windows, Goals: specs})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}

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

	if z, d := proportionZ(before.Bounced, before.Sessions, after.Bounced, after.Sessions); math.Abs(z) >= verdictZ && math.Abs(d) >= verdictBounce {
		add("bounce_rate", d > 0)
	}

	if goals {
		conv := func(w analytics.WindowStats) int64 { return min(w.Converted, w.Visitors) }
		z, d := proportionZ(conv(before), before.Visitors, conv(after), after.Visitors)
		rate := float64(conv(before)) / float64(max(before.Visitors, 1))
		if math.Abs(z) >= verdictZ && math.Abs(d) >= verdictGoal*rate {
			add("goal_rate", d < 0)
		}
	}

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

func (s *Service) outages(ctx context.Context, site store.Site, from, to int64, moved time.Time) []apitypes.SiteOutage {
	out := []apitypes.SiteOutage{}
	if !moved.IsZero() {
		from = max(from, moved.UnixMilli())
	}
	if site.ServiceID == nil || from >= to {
		return out
	}
	f := time.UnixMilli(from).UTC()
	downs, err := s.d.Store.ListSiteDowns(ctx, store.ListSiteDownsParams{ServiceID: site.ServiceID, FromAt: &f, ToAt: time.UnixMilli(to).UTC()})
	if err != nil {
		s.d.Log.Warn("reading a site's outages", "site", site.ID, "err", err)
		return out
	}
	for _, d := range downs {
		o := apitypes.SiteOutage{From: d.StartedAt, To: d.EndedAt}
		if o.From.Before(moved) {
			o.From = moved
		}
		out = append(out, o)
	}
	sorted.By(out, func(a, b apitypes.SiteOutage) int { return a.From.Compare(b.From) })
	return out
}

func (s *Service) moved(ctx context.Context, site int64) (time.Time, error) {
	at, err := s.d.Store.LatestSiteMove(ctx, site)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return at, err
}

const maxUnixMs = 253402300799999

const calendarSpan = 100 * 24 * time.Hour

// Calendar returns the releases of a site's service that went live
// in [from, to) (Unix ms, at most calendarSpan) and the outages of its
// uptime checks there, for the date picker's calendar, and the latest
// releases, for its release ranges. Releases and outages from before the
// site moved to its service are left out.
func (s *Service) Calendar(ctx context.Context, site Site, from, to int64) (apitypes.SiteCalendar, error) {
	if from < 0 || to > maxUnixMs || to <= from || to-from > calendarSpan.Milliseconds() {
		return apitypes.SiteCalendar{}, invalid("the calendar's range must be from before to, at most %d days", int(calendarSpan.Hours()/24))
	}
	out := apitypes.SiteCalendar{Releases: []apitypes.CalendarRelease{}, Outages: []apitypes.SiteOutage{}, Latest: []apitypes.CalendarRelease{}}
	if site.Row.ServiceID == nil {
		return out, nil
	}
	f, t := time.UnixMilli(from).UTC(), time.UnixMilli(to).UTC()
	latest, err := s.d.Store.ListSiteReleases(ctx, store.ListSiteReleasesParams{ServiceID: *site.Row.ServiceID, Max: 3})
	if err != nil {
		return out, err
	}
	moved, err := s.moved(ctx, site.Row.ID)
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
	rows, err := s.d.Store.ListSiteDeploys(ctx, store.ListSiteDeploysParams{ServiceID: *site.Row.ServiceID, FromAt: &f, ToAt: &t})
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		if r.FinishedAt != nil {
			out.Releases = append(out.Releases, apitypes.CalendarRelease{Number: r.Number, At: *r.FinishedAt})
		}
	}
	out.Outages = s.outages(ctx, site.Row, from, to, moved)
	return out, nil
}

func commitLine(msg string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(msg), "\n")
	line = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, line))
	if r := []rune(line); len(r) > 200 {
		return string(r[:199]) + "…"
	}
	return line
}
