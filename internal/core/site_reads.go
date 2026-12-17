package core

import (
	"context"
	"io"
	"strconv"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sites"
	"github.com/NordTempo/tempoDock/internal/store"
)

// StatsQuery is what a site's analytics views ask for (sites.StatsQuery).
type StatsQuery = sites.StatsQuery

// VitalsQuery is what a site's Web Vitals view asks for besides its
// range and filters (sites.VitalsQuery).
type VitalsQuery = sites.VitalsQuery

// ParseFilters reads filters written as dimension:op:value
// ("country:is:NO"), as the API, CLI and MCP tools take them.
func ParseFilters(fs []string) ([]analytics.Filter, error) { return sites.ParseFilters(fs) }

type sitesHost struct{ c *Core }

var _ sites.Host = sitesHost{}

func (h sitesHost) Client() *analytics.Client {
	cl, _ := h.c.analyticsClient()
	return cl
}

func (h sitesHost) ServerLabel(name string, operator bool) string {
	return h.c.serverLabel(name, operator)
}

func (h sitesHost) PublicIPs(srv store.Server) []string { return h.c.installedIngress(srv).publicIPs }

// readSite loads a site the actor may read, for one of its analytics
// views (action says which, for a refusal).
func (c *Core) readSite(ctx context.Context, a Actor, project, name, action string) (sites.Site, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, action)
	if err != nil {
		return sites.Site{}, err
	}
	return s.view(), nil
}

// view is s as the sites package takes it.
func (s siteScope) view() sites.Site { return sites.Site{Row: s.site, Env: s.env} }

// SiteStats returns a site's dashboard (sites.Service.Stats).
func (c *Core) SiteStats(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SiteStats, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteStats{}, err
	}
	return c.sites.Stats(ctx, site, q)
}

// SiteBreakdown returns up to limit values of one dimension
// (sites.Service.Breakdown).
func (c *Core) SiteBreakdown(ctx context.Context, a Actor, project, name string, dim analytics.Dimension, q StatsQuery, limit int) (apitypes.SiteBreakdown, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteBreakdown{}, err
	}
	return c.sites.Breakdown(ctx, site, dim, q, limit)
}

// SitePages returns a site's pages in a range (sites.Service.Pages).
func (c *Core) SitePages(ctx context.Context, a Actor, project, name string, q StatsQuery, limit int) (apitypes.SitePages, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's pages")
	if err != nil {
		return apitypes.SitePages{}, err
	}
	return c.sites.Pages(ctx, site, q, limit)
}

// SiteEvents returns a site's custom events in a range
// (sites.Service.Events).
func (c *Core) SiteEvents(ctx context.Context, a Actor, project, name string, q StatsQuery, limit int) (apitypes.SiteEvents, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's events")
	if err != nil {
		return apitypes.SiteEvents{}, err
	}
	return c.sites.Events(ctx, site, q, limit)
}

// SiteEventProps returns how often a custom event carried each value of
// each of its properties (sites.Service.EventProps).
func (c *Core) SiteEventProps(ctx context.Context, a Actor, project, name, event string, q StatsQuery, limit int) (apitypes.SiteEventProps, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's events")
	if err != nil {
		return apitypes.SiteEventProps{}, err
	}
	return c.sites.EventProps(ctx, site, event, q, limit)
}

// SiteErrors returns a site's error groups in a range
// (sites.Service.Errors).
func (c *Core) SiteErrors(ctx context.Context, a Actor, project, name string, q StatsQuery, limit int) (apitypes.SiteErrors, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteErrors{}, err
	}
	return c.sites.Errors(ctx, site, q, limit)
}

// SiteError returns one error group of a site in a range
// (sites.Service.Error).
func (c *Core) SiteError(ctx context.Context, a Actor, project, name, group string, q StatsQuery) (apitypes.SiteError, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteError{}, err
	}
	return c.sites.Error(ctx, site, group, q)
}

// SiteVitals returns a site's Web Vitals in a range
// (sites.Service.Vitals).
func (c *Core) SiteVitals(ctx context.Context, a Actor, project, name string, v VitalsQuery, q StatsQuery) (apitypes.SiteVitals, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteVitals{}, err
	}
	return c.sites.Vitals(ctx, site, v, q)
}

// SiteReleases compares the time after each of the latest releases of a
// site's service with as long a time before it (sites.Service.Releases).
func (c *Core) SiteReleases(ctx context.Context, a Actor, project, name string) (apitypes.SiteReleases, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteReleases{}, err
	}
	return c.sites.Releases(ctx, site)
}

// SiteCalendar returns the releases and outages of a site's service in
// [from, to), for the date picker (sites.Service.Calendar).
func (c *Core) SiteCalendar(ctx context.Context, a Actor, project, name string, from, to int64) (apitypes.SiteCalendar, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteCalendar{}, err
	}
	return c.sites.Calendar(ctx, site, from, to)
}

// SiteUsers returns the people a site saw in a range, at most limit
// (sites.Service.Users).
func (c *Core) SiteUsers(ctx context.Context, a Actor, project, name string, q StatsQuery, limit int) (apitypes.SiteUsers, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's users")
	if err != nil {
		return apitypes.SiteUsers{}, err
	}
	return c.sites.Users(ctx, site, q, limit)
}

// SiteUser returns the UTC days one person was seen on
// (sites.Service.User).
func (c *Core) SiteUser(ctx context.Context, a Actor, project, name, id string, q StatsQuery) (apitypes.SiteUserDays, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's users")
	if err != nil {
		return apitypes.SiteUserDays{}, err
	}
	return c.sites.User(ctx, site, id, q)
}

// SiteRetention returns a site's cohorts by day or week
// (sites.Service.Retention).
func (c *Core) SiteRetention(ctx context.Context, a Actor, project, name string, q StatsQuery, bucket string) (apitypes.SiteRetention, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's retention")
	if err != nil {
		return apitypes.SiteRetention{}, err
	}
	return c.sites.Retention(ctx, site, q, bucket)
}

// SitePlaces returns the cities a site's visitors were in
// (sites.Service.Places).
func (c *Core) SitePlaces(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SitePlaces, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SitePlaces{}, err
	}
	return c.sites.Places(ctx, site, q)
}

// SiteServers returns which servers answered a site's visitors, named
// for platform operators only (sites.Service.Servers).
func (c *Core) SiteServers(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SiteServers, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's analytics")
	if err != nil {
		return apitypes.SiteServers{}, err
	}
	return c.sites.Servers(ctx, site, q, a.Operator)
}

// SiteBots returns what bots did on a site in a range
// (sites.Service.Bots).
func (c *Core) SiteBots(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SiteBots, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's bots")
	if err != nil {
		return apitypes.SiteBots{}, err
	}
	return c.sites.Bots(ctx, site, q)
}

// SiteSessions returns a site's sessions that began in a range
// (sites.Service.Sessions); they link their replays only for an actor
// who may watch them.
func (c *Core) SiteSessions(ctx context.Context, a Actor, project, name string, q StatsQuery, only []string, before string, limit int) (apitypes.SiteSessions, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's sessions")
	if err != nil {
		return apitypes.SiteSessions{}, err
	}
	mayWatch := func() error {
		return a.checkEnvAccess(apitypes.ScopeRead, "reading a site's replays", s.project, s.env)
	}
	return c.sites.Sessions(ctx, s.view(), q, only, before, limit, mayWatch)
}

// SiteSession returns one session's events, oldest first; its ID is one
// SiteSessions gives (sites.Service.Session).
func (c *Core) SiteSession(ctx context.Context, a Actor, project, name, id string) (apitypes.SiteSessionEvents, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's sessions")
	if err != nil {
		return apitypes.SiteSessionEvents{}, err
	}
	return c.sites.Session(ctx, site, id, a.Operator)
}

// SiteJourneys returns the paths a site's sessions took
// (sites.Service.Journeys).
func (c *Core) SiteJourneys(ctx context.Context, a Actor, project, name string, q StatsQuery, steps, limit int) (apitypes.SiteJourneys, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's journeys")
	if err != nil {
		return apitypes.SiteJourneys{}, err
	}
	return c.sites.Journeys(ctx, site, q, steps, limit)
}

// SiteReplays returns a site's replays that began in a range
// (sites.Service.Replays).
func (c *Core) SiteReplays(ctx context.Context, a Actor, project, name string, q StatsQuery, errorsOnly bool, limit int) (apitypes.SiteReplays, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's replays")
	if err != nil {
		return apitypes.SiteReplays{}, err
	}
	return c.sites.Replays(ctx, site, q, errorsOnly, limit)
}

// SiteReplay returns one replay, found by any of its page loads
// (sites.Service.Replay). Its recording is SiteReplayEvents.
func (c *Core) SiteReplay(ctx context.Context, a Actor, project, name, id string) (apitypes.ReplayDetail, error) {
	site, err := c.readSite(ctx, a, project, name, "watching a site's replays")
	if err != nil {
		return apitypes.ReplayDetail{}, err
	}
	return c.sites.Replay(ctx, site, id)
}

// SiteReplayEvents opens a replay's recording for the player to stream
// and close (sites.Service.ReplayData). Every call is audited: watching
// a replay can show what a visitor typed or read.
func (c *Core) SiteReplayEvents(ctx context.Context, a Actor, project, name, id string, gzipped bool) (body io.ReadCloser, zipped bool, err error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "watching a site's replays")
	if err != nil {
		return nil, false, err
	}
	d, err := c.sites.Replay(ctx, s.view(), id)
	if err != nil {
		return nil, false, err
	}
	body, zipped, err = c.sites.ReplayData(ctx, s.view(), d, gzipped)
	if err != nil {
		return nil, false, err
	}
	c.audit(ctx, a, "analytics.replay_view", &s.project, &s.env, s.site.Name,
		"watched replay "+d.ID+" ("+strconv.Itoa(d.Segments)+" page loads from "+d.Start.Format(time.DateTime)+" UTC)")
	return body, zipped, nil
}

// SiteTracking says whether a site's tracking script works
// (sites.Service.Tracking). Scope: read.
func (c *Core) SiteTracking(ctx context.Context, a Actor, project, name string) (apitypes.SiteTracking, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's tracking")
	if err != nil {
		return apitypes.SiteTracking{}, err
	}
	return c.sites.Tracking(ctx, site)
}

// CheckSiteTracking checks a site's pages now and returns its tracking
// (sites.Service.CheckTracking). Scope: read: it reads public pages, as
// any visitor could.
func (c *Core) CheckSiteTracking(ctx context.Context, a Actor, project, name string) (apitypes.SiteTracking, error) {
	site, err := c.readSite(ctx, a, project, name, "checking a site's tracking")
	if err != nil {
		return apitypes.SiteTracking{}, err
	}
	return c.sites.CheckTracking(ctx, site)
}

// AllowLoopbackSiteChecks lets tracking checks and replay assets fetch
// this server's own addresses, which they never may in production. For
// tests whose sites listen on 127.0.0.1.
func (c *Core) AllowLoopbackSiteChecks(allow bool) { c.sites.AllowLoopback(allow) }

// SiteAsset fetches an image or font of one of the site's pages for its
// replays (sites.Service.Asset). The caller closes the body. Scope: read,
// and the replays permission, as the replays themselves. Access is
// checked before it waits for a fetch slot, so a caller who can't read
// the site never queues, and again once it has one, so a site moved or
// renamed during the wait isn't fetched for. The caller's grants are the
// ones its request was authenticated with, as for every request; a wait
// is short, as each fetch ahead holds its slot for 30 seconds at most
// (the API's write deadline).
func (c *Core) SiteAsset(ctx context.Context, a Actor, project, name, raw string) (io.ReadCloser, string, error) {
	if _, err := c.readSite(ctx, a, project, name, "watching a site's replays"); err != nil {
		return nil, "", err
	}
	release, err := c.sites.AssetSlot(ctx)
	if err != nil {
		return nil, "", err
	}
	site, err := c.readSite(ctx, a, project, name, "watching a site's replays")
	if err != nil {
		release()
		return nil, "", err
	}
	if c.Demo() {
		release()
		return nil, "", notFound("the demo's sites aren't real, so its replays load no images")
	}
	return c.sites.Asset(ctx, site, raw, release)
}
