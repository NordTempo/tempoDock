package sites

import (
	"context"
	"errors"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Places returns the cities a site's visitors were in, with their
// coordinates (ADR 0117), for the Globe's map. It takes the dashboard's
// filters.
func (s *Service) Places(ctx context.Context, site Site, q StatsQuery) (apitypes.SitePlaces, error) {
	if err := CheckFilters(q.Filters); err != nil {
		return apitypes.SitePlaces{}, err
	}
	var err error
	if q.Filters, err = s.ServiceFilters(ctx, site, q.Filters); err != nil {
		return apitypes.SitePlaces{}, err
	}
	from, to, err := q.Span(now())
	if err != nil {
		return apitypes.SitePlaces{}, err
	}
	cl := s.d.Host.Client()
	if cl == nil {
		return apitypes.SitePlaces{}, offline(AnalyticsOff)
	}
	places, err := cl.Places(ctx, analytics.PlacesQuery{Site: site.Row.ID, From: from, To: to, Filters: q.Filters})
	if errors.Is(err, analytics.ErrOffline) || errors.Is(err, analytics.ErrBusy) {
		return apitypes.SitePlaces{}, offline("the analytics server is offline or busy; try again in a moment")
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
