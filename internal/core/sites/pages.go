package sites

import (
	"context"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Pages and events (ADR 0121): each page's visitors, views, time on it,
// bounces, exits and LCP, and each custom event's count with its change
// and properties. Read with project read permission, like the rest of a
// site's analytics. They see no further back than the site's event
// retention.

// Pages returns a site's pages in a range that match its filters,
// the most visited first: at most limit, each with its visitors per
// bucket and its LCP's 75th percentile. An unreachable store gives none
// and StoreOnline false.
func (s *Service) Pages(ctx context.Context, site Site, q StatsQuery, limit int) (apitypes.SitePages, error) {
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SitePages{}, err
	}
	out := apitypes.SitePages{Site: site.Row.Name, From: query.From, To: query.To, Bucket: bucketFor(query), Pages: []apitypes.SitePage{}}
	if out.Notice, err = s.RetentionNotice(ctx, site, query.From); err != nil {
		return out, err
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	_, cutoff, err := s.eventRetention(ctx, site)
	if err != nil {
		return out, err
	}
	query.From = max(query.From, min(cutoff, query.To-1))
	limit = min(max(limit, 1), analytics.MaxPages)
	pages, err := cl.Pages(ctx, analytics.PagesQuery{Query: query, Bucket: analytics.Bucket(out.Bucket), Limit: limit})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, p := range pages {
		out.Pages = append(out.Pages, apitypes.SitePage{Path: p.Path, Visitors: p.Visitors, Views: p.Views, Entries: p.Entries,
			Bounces: p.Bounces, Exits: p.Exits, TimeOnPageMs: p.TimeOnPage, LCPMs: p.LCP, Series: countPoints(p.Series)})
	}
	return out, nil
}

// Events returns a site's custom events in a range that match its
// filters, the most frequent first: at most limit, each with its count
// per bucket and in the range of the same length just before.
func (s *Service) Events(ctx context.Context, site Site, q StatsQuery, limit int) (apitypes.SiteEvents, error) {
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteEvents{}, err
	}
	out := apitypes.SiteEvents{Site: site.Row.Name, From: query.From, To: query.To, Bucket: bucketFor(query), Events: []apitypes.SiteEvent{}}
	if out.Notice, err = s.RetentionNotice(ctx, site, query.From); err != nil {
		return out, err
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	limit = min(max(limit, 1), analytics.MaxEvents)
	events, err := cl.Events(ctx, analytics.EventsQuery{Query: query, Bucket: analytics.Bucket(out.Bucket), Limit: limit})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}

	before := map[string]int64{}
	prev := query
	prev.From, prev.To = query.From-(query.To-query.From), query.From
	_, cutoff, err := s.eventRetention(ctx, site)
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

// EventProps returns how often a custom event carried each value of
// each of its properties in a range, the most frequent first, at most
// limit rows.
func (s *Service) EventProps(ctx context.Context, site Site, event string, q StatsQuery, limit int) (apitypes.SiteEventProps, error) {
	if event == "" {
		return apitypes.SiteEventProps{}, invalid("name the event whose properties to read; `dock analytics events` lists them")
	}
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteEventProps{}, err
	}
	out := apitypes.SiteEventProps{Site: site.Row.Name, Event: event, From: query.From, To: query.To, Props: []apitypes.SiteEventProp{}}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	props, err := cl.EventProps(ctx, analytics.EventPropsQuery{Query: query, Event: event, Limit: min(max(limit, 1), analytics.MaxEventProps)})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, p := range props {
		out.Props = append(out.Props, apitypes.SiteEventProp(p))
	}
	return out, nil
}
