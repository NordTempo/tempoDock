package sites

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Sessions and journeys (ADR 0120): a site's visits one by one, and the
// paths they took through its pages. Read with project read permission,
// like the rest of a site's analytics.

// Sessions returns a site's sessions that began in a range and
// match its filters, newest first: at most limit, past before (the page
// before's next, empty for the newest) and with every flag in only. An
// unreachable store gives none and StoreOnline false. mayWatch says
// why the caller may not watch the site's replays, nil if they may; it
// is asked once the flags are valid, and a refusal turns the replay
// flag away and links no session to its replay.
func (s *Service) Sessions(ctx context.Context, site Site, q StatsQuery, only []string, before string, limit int, mayWatch func() error) (apitypes.SiteSessions, error) {
	flags := make([]analytics.SessionFlag, len(only))
	for i, f := range only {
		flags[i] = analytics.SessionFlag(f)
		if !slices.Contains(analytics.SessionFlags, flags[i]) {
			return apitypes.SiteSessions{}, invalid("%q isn't a session flag; use long, bounced, goal, replay, slow or error", f)
		}
	}
	replayErr := mayWatch()
	if replayErr != nil && slices.Contains(flags, analytics.FlagReplay) {
		return apitypes.SiteSessions{}, replayErr
	}
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteSessions{}, err
	}
	goals, err := s.d.Store.ListSiteGoals(ctx, site.Row.ID)
	if err != nil {
		return apitypes.SiteSessions{}, err
	}
	out := apitypes.SiteSessions{Site: site.Row.Name, From: query.From, To: query.To, Sessions: []apitypes.SiteSession{}}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	res, err := cl.Sessions(ctx, analytics.SessionsQuery{Query: query, Only: flags, Goals: goalSpecs(goals), Before: before,
		Limit: min(max(limit, 1), analytics.MaxSessions)})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	out.Next = res.Next
	for _, x := range res.Sessions {
		if replayErr != nil {
			x.Replay = ""
		}
		out.Sessions = append(out.Sessions, apitypes.SiteSession{ID: x.ID + "-" + strconv.FormatInt(x.Start, 10), Visitor: x.Visitor, Start: x.Start, End: x.End,
			Pages: x.Pages, Events: x.Events, Errors: x.Errors, Entry: x.Entry, Exit: x.Exit, Channel: x.Channel, Referrer: x.Referrer,
			Country: x.Country, Region: x.Region, City: x.City, Browser: x.Browser, OS: x.OS, Device: x.Device, Screen: x.Screen,
			SlowestByteMs: x.SlowestByte, Goal: x.Goal, Replay: x.Replay})
	}
	return out, nil
}

func goalSpecs(goals []store.SiteGoal) []analytics.GoalSpec {
	out := make([]analytics.GoalSpec, len(goals))
	for i, g := range goals {
		out[i] = analytics.GoalSpec{Kind: analytics.GoalKind(g.Kind), Match: g.Match}
	}
	return out
}

// Session returns one session's events, oldest first: its page
// views with the server that answered each and the release that served
// it, custom events, outbound clicks and errors. Its ID, as Sessions
// gives it, is the store's and its start (Unix ms), which bounds the
// store's scan: "ID-START".
func (s *Service) Session(ctx context.Context, site Site, id string, operator bool) (apitypes.SiteSessionEvents, error) {
	i := strings.LastIndexByte(id, '-')
	at, err := strconv.ParseInt(id[i+1:], 10, 64)
	if i < 1 || err != nil {
		return apitypes.SiteSessionEvents{}, invalid("%q isn't a session ID; take one from the session list", id)
	}
	cl := s.d.Host.Client()
	if cl == nil {
		return apitypes.SiteSessionEvents{}, offline(AnalyticsOff)
	}
	events, err := cl.Session(ctx, analytics.SessionQuery{Site: site.Row.ID, Session: id[:i], At: at})
	online, msg, err := StoreStatus(err)
	if err != nil {
		return apitypes.SiteSessionEvents{}, err
	}
	if !online {
		return apitypes.SiteSessionEvents{}, offline("%s", msg)
	}
	if len(events) == 0 {
		return apitypes.SiteSessionEvents{}, notFound("site %s has no session %s that began then; it may be past the site's event retention", site.Row.Name, id)
	}
	releases := make([]int64, len(events))
	for i, e := range events {
		releases[i] = e.Release
	}
	labels := s.ReleaseLabels(ctx, releases)
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		return apitypes.SiteSessionEvents{}, err
	}
	names := make(map[int64]string, len(servers))
	for _, srv := range servers {
		names[srv.ID] = s.d.Host.ServerLabel(srv.Name, operator)
	}
	out := apitypes.SiteSessionEvents{Site: site.Row.Name, Session: id, Events: make([]apitypes.SessionEvent, len(events))}
	for i, e := range events {
		out.Events[i] = apitypes.SessionEvent{At: e.At, Kind: sessionKinds[e.Kind], Name: e.Name, Path: e.Path, Props: e.Props,
			FirstByteMs: e.FirstByte, Server: names[e.Server], Release: labels[e.Release]}
	}
	return out, nil
}

var sessionKinds = map[analytics.Kind]string{analytics.KindPageview: "pageview", analytics.KindEvent: "event",
	analytics.KindOutbound: "outbound", analytics.KindError: "error"}

// Journeys returns the paths a site's sessions took that began in a
// range and match its filters: their first steps page views (2 to 5),
// the most common first, at most limit.
func (s *Service) Journeys(ctx context.Context, site Site, q StatsQuery, steps, limit int) (apitypes.SiteJourneys, error) {
	if steps < 2 || steps > analytics.MaxSteps {
		return apitypes.SiteJourneys{}, invalid("steps is 2 to %d, not %d", analytics.MaxSteps, steps)
	}
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteJourneys{}, err
	}
	out := apitypes.SiteJourneys{Site: site.Row.Name, From: query.From, To: query.To, Steps: steps, Journeys: []apitypes.Journey{}}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	res, err := cl.Journeys(ctx, analytics.JourneysQuery{Query: query, Steps: steps, Limit: min(max(limit, 1), analytics.MaxJourneys)})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, j := range res {
		out.Journeys = append(out.Journeys, apitypes.Journey(j))
		out.Sessions += j.Sessions
	}
	return out, nil
}
