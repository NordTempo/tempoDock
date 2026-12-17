package sites

import (
	"context"
	"io"
	"slices"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Session replays (ADR 0037, phase A3): read with project read
// permission, like the rest of a site's analytics, but every replay
// opened is audited, since a recording can show what a visitor typed or
// read on the page.

// Replays returns a site's replays that began in a range, newest
// first; errorsOnly keeps those with an error. Filters take page,
// country, browser, os, device and release. An unreachable store gives
// none and StoreOnline false.
func (s *Service) Replays(ctx context.Context, site Site, q StatsQuery, errorsOnly bool, limit int) (apitypes.SiteReplays, error) {
	for _, f := range q.Filters {
		if !slices.Contains(analytics.ReplayDimensions, f.Dimension) {
			return apitypes.SiteReplays{}, invalid("replays filter by page, country, browser, os, device and release; %q isn't one of them", f.Dimension)
		}
	}
	if err := CheckFilters(q.Filters); err != nil {
		return apitypes.SiteReplays{}, err
	}
	from, to, err := q.Span(now())
	if err != nil {
		return apitypes.SiteReplays{}, err
	}
	set, err := s.d.Host.Settings(ctx, site.Row)
	if err != nil {
		return apitypes.SiteReplays{}, err
	}
	out := apitypes.SiteReplays{Site: site.Row.Name, From: from, To: to, Replays: []apitypes.Replay{}, Recording: *set.Replay, SampleRate: *set.ReplaySampleRate,
		WaitsForConsent: *set.Consent != apitypes.ConsentNone}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	list, err := cl.Replays(ctx, analytics.ReplaysQuery{Site: site.Row.ID, From: from, To: to, Filters: q.Filters,
		ErrorsOnly: errorsOnly, Limit: min(max(limit, 1), analytics.MaxReplays)})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	ids := make([]int64, len(list))
	for i, r := range list {
		ids[i] = r.Release
	}
	labels := s.ReleaseLabels(ctx, ids)
	for _, r := range list {
		out.Replays = append(out.Replays, toReplay(r, labels))
	}
	return out, nil
}

func toReplay(r analytics.Replay, labels map[int64]string) apitypes.Replay {
	out := apitypes.Replay{ID: r.ID, Start: time.UnixMilli(r.Start).UTC(), End: time.UnixMilli(r.End).UTC(), Segments: r.Segments,
		EntryPath: r.EntryPath, ExitPath: r.ExitPath, Country: r.Country, Browser: r.Browser, OS: r.OS, Device: r.Device,
		Release: labels[r.Release], Errors: r.Errors, Events: r.Events, Bytes: r.Bytes}
	for _, m := range r.Marks {
		out.Marks = append(out.Marks, apitypes.ReplayMark{T: m.T, Kind: kindNames[m.Kind], Name: m.Name})
	}
	return out
}

var kindNames = map[analytics.Kind]string{analytics.KindPageview: "pageview", analytics.KindEvent: "event", analytics.KindError: "error"}

// Replay returns one replay, found by any of its page loads: its
// segments and timeline. Its recording is ReplayData.
func (s *Service) Replay(ctx context.Context, site Site, id string) (apitypes.ReplayDetail, error) {
	cl := s.d.Host.Client()
	if cl == nil {
		return apitypes.ReplayDetail{}, offline(AnalyticsOff)
	}
	d, err := cl.Replay(ctx, analytics.ReplayQuery{Site: site.Row.ID, ID: id})
	online, msg, err := StoreStatus(err)
	if err != nil {
		return apitypes.ReplayDetail{}, err
	}
	if !online {
		return apitypes.ReplayDetail{}, offline("%s", msg)
	}
	out := apitypes.ReplayDetail{Site: site.Row.Name, Replay: toReplay(d.Replay, s.ReleaseLabels(ctx, []int64{d.Release})),
		SegmentList: []apitypes.ReplaySegment{}, Timeline: []apitypes.TimelineItem{}}
	for _, sg := range d.SegmentList {
		out.SegmentList = append(out.SegmentList, apitypes.ReplaySegment{ID: sg.ID, Start: time.UnixMilli(sg.Start).UTC(),
			End: time.UnixMilli(sg.End).UTC(), Path: sg.Path, SkewMS: sg.Skew, Bytes: sg.Bytes})
	}
	for _, it := range d.Timeline {
		out.Timeline = append(out.Timeline, apitypes.TimelineItem{At: time.UnixMilli(it.T).UTC(), Kind: kindNames[it.Kind], Path: it.Path,
			Name: it.Name, Group: it.Group})
	}
	return out, nil
}

// ReplayData opens the recording of d, a replay Replay returned: every
// page load's rrweb events in order, for the player to stream and close:
// JSON lines, a {"segment": id} line before each page load's chunks,
// each chunk a JSON array of rrweb events. With gzipped it may come
// gzip-compressed (zipped says so), as the store sent it.
func (s *Service) ReplayData(ctx context.Context, site Site, d apitypes.ReplayDetail, gzipped bool) (body io.ReadCloser, zipped bool, err error) {
	cl := s.d.Host.Client()
	if cl == nil {
		return nil, false, offline(AnalyticsOff)
	}
	segments := make([]string, len(d.SegmentList))
	for i, sg := range d.SegmentList {
		segments[i] = sg.ID
	}
	body, zipped, err = cl.ReplayData(ctx, site.Row.ID, segments, gzipped)
	online, msg, err := StoreStatus(err)
	if err != nil {
		return nil, false, err
	}
	if !online {
		return nil, false, offline("%s", msg)
	}
	return body, zipped, nil
}
