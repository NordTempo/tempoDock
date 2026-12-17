package core

import (
	"context"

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

func (h sitesHost) Settings(ctx context.Context, site store.Site) (apitypes.SiteSettings, error) {
	defaults, err := h.c.siteDefaults(ctx)
	if err != nil {
		return apitypes.SiteSettings{}, err
	}
	return mergeSettings(defaults, siteOverrides(site)), nil
}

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
