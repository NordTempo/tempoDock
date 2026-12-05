package core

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

// SiteSessions returns a site's sessions that began in a range and
// match its filters, newest first: at most limit, past before (the page
// before's next, empty for the newest) and with every flag in only. An
// unreachable store gives none and StoreOnline false.
func (c *Core) SiteSessions(ctx context.Context, a Actor, project, name string, q StatsQuery, only []string, before string, limit int) (apitypes.SiteSessions, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's sessions")
	if err != nil {
		return apitypes.SiteSessions{}, err
	}
	flags := make([]analytics.SessionFlag, len(only))
	for i, f := range only {
		flags[i] = analytics.SessionFlag(f)
		if !slices.Contains(analytics.SessionFlags, flags[i]) {
			return apitypes.SiteSessions{}, invalid("%q isn't a session flag; use long, bounced, goal, replay, slow or error", f)
		}
	}
	// Which sessions have a replay is the replay list's to tell: the
	// replay flag and IDs follow its permission.
	replayErr := a.checkEnvAccess(apitypes.ScopeRead, "reading a site's replays", s.project, s.env)
	if replayErr != nil && slices.Contains(flags, analytics.FlagReplay) {
		return apitypes.SiteSessions{}, replayErr
	}
	query, err := c.statsQuery(ctx, s, q)
	if err != nil {
		return apitypes.SiteSessions{}, err
	}
	goals, err := c.store.ListSiteGoals(ctx, s.site.ID)
	if err != nil {
		return apitypes.SiteSessions{}, err
	}
	out := apitypes.SiteSessions{Site: s.site.Name, From: query.From, To: query.To, Sessions: []apitypes.SiteSession{}}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	res, err := cl.Sessions(ctx, analytics.SessionsQuery{Query: query, Only: flags, Goals: goalSpecs(goals), Before: before,
		Limit: min(max(limit, 1), analytics.MaxSessions)})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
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

// goalSpecs are a site's goals as the store matches them.
func goalSpecs(goals []store.SiteGoal) []analytics.GoalSpec {
	out := make([]analytics.GoalSpec, len(goals))
	for i, g := range goals {
		out[i] = analytics.GoalSpec{Kind: analytics.GoalKind(g.Kind), Match: g.Match}
	}
	return out
}

// SiteSession returns one session's events, oldest first: its page
// views with the server that answered each and the release that served
// it, custom events, outbound clicks and errors. Its ID, as SiteSessions
// gives it, is the store's and its start (Unix ms), which bounds the
// store's scan: "ID-START".
func (c *Core) SiteSession(ctx context.Context, a Actor, project, name, id string) (apitypes.SiteSessionEvents, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's sessions")
	if err != nil {
		return apitypes.SiteSessionEvents{}, err
	}
	i := strings.LastIndexByte(id, '-')
	at, err := strconv.ParseInt(id[i+1:], 10, 64)
	if i < 1 || err != nil {
		return apitypes.SiteSessionEvents{}, invalid("%q isn't a session ID; take one from the session list", id)
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		return apitypes.SiteSessionEvents{}, errf(apitypes.CodeServerOffline, analyticsOff)
	}
	events, err := cl.Session(ctx, analytics.SessionQuery{Site: s.site.ID, Session: id[:i], At: at})
	online, msg, err := storeStatus(err)
	if err != nil {
		return apitypes.SiteSessionEvents{}, err
	}
	if !online {
		return apitypes.SiteSessionEvents{}, errf(apitypes.CodeServerOffline, "%s", msg)
	}
	if len(events) == 0 {
		return apitypes.SiteSessionEvents{}, notFound("site %s has no session %s that began then; it may be past the site's event retention", s.site.Name, id)
	}
	releases := make([]int64, len(events))
	for i, e := range events {
		releases[i] = e.Release
	}
	labels := c.releaseLabels(ctx, releases)
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return apitypes.SiteSessionEvents{}, err
	}
	names := make(map[int64]string, len(servers))
	for _, srv := range servers {
		names[srv.ID] = c.serverLabel(srv.Name, a.Operator)
	}
	out := apitypes.SiteSessionEvents{Site: s.site.Name, Session: id, Events: make([]apitypes.SessionEvent, len(events))}
	for i, e := range events {
		out.Events[i] = apitypes.SessionEvent{At: e.At, Kind: sessionKinds[e.Kind], Name: e.Name, Path: e.Path, Props: e.Props,
			FirstByteMs: e.FirstByte, Server: names[e.Server], Release: labels[e.Release]}
	}
	return out, nil
}

// sessionKinds name the event kinds a session shows.
var sessionKinds = map[analytics.Kind]string{analytics.KindPageview: "pageview", analytics.KindEvent: "event",
	analytics.KindOutbound: "outbound", analytics.KindError: "error"}

// SiteJourneys returns the paths a site's sessions took that began in a
// range and match its filters: their first steps page views (2 to 5),
// the most common first, at most limit.
func (c *Core) SiteJourneys(ctx context.Context, a Actor, project, name string, q StatsQuery, steps, limit int) (apitypes.SiteJourneys, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's journeys")
	if err != nil {
		return apitypes.SiteJourneys{}, err
	}
	if steps < 2 || steps > analytics.MaxSteps {
		return apitypes.SiteJourneys{}, invalid("steps is 2 to %d, not %d", analytics.MaxSteps, steps)
	}
	query, err := c.statsQuery(ctx, s, q)
	if err != nil {
		return apitypes.SiteJourneys{}, err
	}
	out := apitypes.SiteJourneys{Site: s.site.Name, From: query.From, To: query.To, Steps: steps, Journeys: []apitypes.Journey{}}
	cl, _ := c.analyticsClient()
	if cl == nil {
		out.StoreError = analyticsOff
		return out, nil
	}
	res, err := cl.Journeys(ctx, analytics.JourneysQuery{Query: query, Steps: steps, Limit: min(max(limit, 1), analytics.MaxJourneys)})
	if out.StoreOnline, out.StoreError, err = storeStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for _, j := range res {
		out.Journeys = append(out.Journeys, apitypes.Journey(j))
		out.Sessions += j.Sessions
	}
	return out, nil
}
