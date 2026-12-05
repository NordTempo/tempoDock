package core

import (
	"context"
	"fmt"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Pages and events (ADR 0121): each page's visitors, views, time on it,
// bounces, exits and LCP, and each custom event's count with its change
// and properties. Read with project read permission, like the rest of a
// site's analytics. They read raw events, so they see no further back
// than the site's event retention.

// SitePages returns a site's pages in a range that match its filters,
// the most visited first: at most limit, each with its visitors per
// bucket and its LCP's 75th percentile. An unreachable store gives none
// and StoreOnline false.
func (c *Core) SitePages(ctx context.Context, a Actor, project, name string, q StatsQuery, limit int) (apitypes.SitePages, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's pages")
	if err != nil {
		return apitypes.SitePages{}, err
	}
	query, err := c.statsQuery(ctx, s, q)
	if err != nil {
		return apitypes.SitePages{}, err
	}
	out := apitypes.SitePages{Site: s.site.Name, From: query.From, To: query.To, Bucket: bucketFor(query), Pages: []apitypes.SitePage{}}
	if out.Notice, err = c.retentionNotice(ctx, s, query.From); err != nil {
		return out, err
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	limit = min(max(limit, 1), analytics.MaxPages)
	pages, err := cl.Pages(ctx, analytics.PagesQuery{Query: query, Bucket: analytics.Bucket(out.Bucket), Limit: limit})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, p := range pages {
		out.Pages = append(out.Pages, apitypes.SitePage{Path: p.Path, Visitors: p.Visitors, Views: p.Views, Entries: p.Entries,
			Bounces: p.Bounces, Exits: p.Exits, TimeOnPageMs: p.TimeOnPage, LCPMs: p.LCP, Series: countPoints(p.Series)})
	}
	return out, nil
}

// SiteEvents returns a site's custom events in a range that match its
// filters, the most frequent first: at most limit, each with its count
// per bucket and in the range of the same length just before.
func (c *Core) SiteEvents(ctx context.Context, a Actor, project, name string, q StatsQuery, limit int) (apitypes.SiteEvents, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's events")
	if err != nil {
		return apitypes.SiteEvents{}, err
	}
	query, err := c.statsQuery(ctx, s, q)
	if err != nil {
		return apitypes.SiteEvents{}, err
	}
	out := apitypes.SiteEvents{Site: s.site.Name, From: query.From, To: query.To, Bucket: bucketFor(query), Events: []apitypes.SiteEvent{}}
	if out.Notice, err = c.retentionNotice(ctx, s, query.From); err != nil {
		return out, err
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	limit = min(max(limit, 1), analytics.MaxEvents)
	events, err := cl.Events(ctx, analytics.EventsQuery{Query: query, Bucket: analytics.Bucket(out.Bucket), Limit: limit})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	// The range before counts the events listed, whatever their rank was
	// then. Unread, or past the event retention, their change is unknown
	// rather than "new".
	before := map[string]int64{}
	prev := query
	prev.From, prev.To = query.From-(query.To-query.From), query.From
	_, cutoff, err := c.eventRetention(ctx, s)
	if err != nil {
		return out, err
	}
	if len(events) > 0 && prev.From >= cutoff {
		names := make([]string, len(events))
		for i, e := range events {
			names[i] = e.Name
		}
		if p, err := cl.Events(ctx, analytics.EventsQuery{Query: prev, Names: names, Limit: analytics.MaxEvents}); err == nil {
			out.Compared = true
			for _, e := range p {
				before[e.Name] = e.Count
			}
		}
	}
	for _, e := range events {
		out.Events = append(out.Events, apitypes.SiteEvent{Name: e.Name, Count: e.Count, Visitors: e.Visitors,
			Previous: before[e.Name], Series: countPoints(e.Series)})
	}
	return out, nil
}

// SiteEventProps returns how often a custom event carried each value of
// each of its properties in a range, the most frequent first, at most
// limit rows.
func (c *Core) SiteEventProps(ctx context.Context, a Actor, project, name, event string, q StatsQuery, limit int) (apitypes.SiteEventProps, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's events")
	if err != nil {
		return apitypes.SiteEventProps{}, err
	}
	if event == "" {
		return apitypes.SiteEventProps{}, invalid("name the event whose properties to read; `dock analytics events` lists them")
	}
	query, err := c.statsQuery(ctx, s, q)
	if err != nil {
		return apitypes.SiteEventProps{}, err
	}
	out := apitypes.SiteEventProps{Site: s.site.Name, Event: event, From: query.From, To: query.To, Props: []apitypes.SiteEventProp{}}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	props, err := cl.EventProps(ctx, analytics.EventPropsQuery{Query: query, Event: event, Limit: min(max(limit, 1), analytics.MaxEventProps)})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, p := range props {
		out.Props = append(out.Props, apitypes.SiteEventProp(p))
	}
	return out, nil
}

// bucketFor is the series bucket for q's range: hours up to two days,
// days past that, as the dashboard's.
func bucketFor(q analytics.Query) string {
	if q.To-q.From <= 2*24*time.Hour.Milliseconds() {
		return "hour"
	}
	return "day"
}

// countPoints are a store series as the API's.
func countPoints(ps []analytics.CountPoint) []apitypes.CountPoint {
	out := make([]apitypes.CountPoint, len(ps))
	for i, p := range ps {
		out[i] = apitypes.CountPoint(p)
	}
	return out
}

// retentionNotice says when a range starting at from reaches past the
// site's event retention, which views over raw events see no further
// than; empty when it doesn't.
func (c *Core) retentionNotice(ctx context.Context, s siteScope, from int64) (string, error) {
	days, cutoff, err := c.eventRetention(ctx, s)
	if err != nil || from >= cutoff {
		return "", err
	}
	return fmt.Sprintf("this view only sees the last %d days, the site's event retention", days), nil
}

// eventRetention is the site's event retention in days and the Unix ms
// before which its raw events are gone.
func (c *Core) eventRetention(ctx context.Context, s siteScope) (int, int64, error) {
	defaults, err := c.siteDefaults(ctx)
	if err != nil {
		return 0, 0, err
	}
	days := *mergeSettings(defaults, siteOverrides(s.site)).EventRetentionDays
	return days, now().AddDate(0, 0, -days).UnixMilli(), nil
}
