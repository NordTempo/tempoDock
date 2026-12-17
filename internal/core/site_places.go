package core

import (
	"context"
	"errors"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sites"
)

// SitePlaces returns the cities a site's visitors were in, with their
// coordinates (ADR 0117), for the Globe's map. It takes the dashboard's
// filters.
func (c *Core) SitePlaces(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SitePlaces, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeRead, "reading a site's analytics")
	if err != nil {
		return apitypes.SitePlaces{}, err
	}
	if err := sites.CheckFilters(q.Filters); err != nil {
		return apitypes.SitePlaces{}, err
	}
	if q.Filters, err = c.sites.ServiceFilters(ctx, s.view(), q.Filters); err != nil {
		return apitypes.SitePlaces{}, err
	}
	from, to, err := q.Span(now())
	if err != nil {
		return apitypes.SitePlaces{}, err
	}
	cl, _ := c.analyticsClient()
	if cl == nil {
		return apitypes.SitePlaces{}, errf(apitypes.CodeServerOffline, sites.AnalyticsOff)
	}
	places, err := cl.Places(ctx, analytics.PlacesQuery{Site: s.site.ID, From: from, To: to, Filters: q.Filters})
	if errors.Is(err, analytics.ErrOffline) || errors.Is(err, analytics.ErrBusy) {
		return apitypes.SitePlaces{}, errf(apitypes.CodeServerOffline, "the analytics server is offline or busy; try again in a moment")
	}
	if err != nil {
		return apitypes.SitePlaces{}, err
	}
	out := apitypes.SitePlaces{Places: make([]apitypes.Place, len(places))}
	for i, p := range places {
		out.Places[i] = apitypes.Place(p)
	}
	return out, nil
}
