package sites

import (
	"context"
	"encoding/json/v2"
	"strings"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Goals and funnels (ADR 0037, phase A4): Dock keeps what they are, per
// site; the analytics store counts them over a range's events, with the
// dashboard's filters. Reading takes project read, changing them deploy.

const maxFunnels = 20

func checkGoalStep(s apitypes.GoalStep) error {
	switch s.Kind {
	case string(analytics.GoalPage):
		if !strings.HasPrefix(s.Match, "/") || len(s.Match) > 200 {
			return invalid("a page goal is a path starting with / (* matches anything), at most 200 characters, not %q", s.Match)
		}
	case string(analytics.GoalEvent):
		if s.Match == "" || len(s.Match) > 120 {
			return invalid("an event goal is the event's name, as dock.track sends it: 1 to 120 characters")
		}
	default:
		return invalid("a goal is a page or an event, not %q", s.Kind)
	}
	return nil
}

func checkGoalName(name string) error {
	if name == "" || len(name) > 60 || strings.TrimSpace(name) != name {
		return invalid("a goal or funnel's name is 1 to 60 characters, without spaces around it")
	}
	return nil
}

// Goals returns a site's goals with their conversions in a range. An
// unreachable store gives the goals without counts and StoreOnline false.
func (s *Service) Goals(ctx context.Context, site Site, q StatsQuery) (apitypes.SiteGoals, error) {
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteGoals{}, err
	}
	rows, err := s.d.Store.ListSiteGoals(ctx, site.Row.ID)
	if err != nil {
		return apitypes.SiteGoals{}, err
	}
	out := apitypes.SiteGoals{Site: site.Row.Name, From: query.From, To: query.To, Goals: make([]apitypes.Goal, len(rows))}
	specs := make([]analytics.GoalSpec, len(rows))
	for i, r := range rows {
		out.Goals[i] = apitypes.Goal{Name: r.Name, Kind: r.Kind, Match: r.Match}
		specs[i] = analytics.GoalSpec{Kind: analytics.GoalKind(r.Kind), Match: r.Match}
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	if len(rows) == 0 {
		out.StoreOnline = true
		return out, nil
	}
	res, err := cl.Goals(ctx, analytics.GoalsQuery{Query: query, Goals: specs})
	var o analytics.Overview
	if err == nil {
		o, err = cl.Overview(ctx, query)
	}
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	out.Visitors = o.Visitors
	for i, r := range res {
		g := &out.Goals[i]
		g.Visitors, g.Sessions, g.Count = r.Visitors, r.Sessions, r.Count
		if o.Visitors > 0 {
			g.Rate = min(1, float64(r.Visitors)/float64(o.Visitors))
		}
	}
	return out, nil
}

// AddGoal adds a goal to a site, made by the person named by.
func (s *Service) AddGoal(ctx context.Context, site Site, req apitypes.CreateGoalRequest, by string) (apitypes.Goal, error) {
	if err := checkGoalName(req.Name); err != nil {
		return apitypes.Goal{}, err
	}
	if err := checkGoalStep(req.GoalStep); err != nil {
		return apitypes.Goal{}, err
	}
	var row store.SiteGoal
	err := s.d.Store.Tx(ctx, func(q *store.Queries) error {
		goals, err := q.ListSiteGoals(ctx, site.Row.ID)
		if err != nil {
			return err
		}
		if len(goals) >= analytics.MaxGoals {
			return conflict("site %s has %d goals, the most a site can have; remove one first", site.Row.Name, analytics.MaxGoals)
		}
		for _, g := range goals {
			if g.Name == req.Name {
				return conflict("site %s has a goal named %q", site.Row.Name, req.Name)
			}
		}
		row, err = q.AddSiteGoal(ctx, store.AddSiteGoalParams{SiteID: site.Row.ID, Name: req.Name, Kind: req.Kind, Match: req.Match,
			CreatedBy: by, CreatedAt: now()})
		return err
	})
	if err != nil {
		return apitypes.Goal{}, err
	}
	return apitypes.Goal{Name: row.Name, Kind: row.Kind, Match: row.Match}, nil
}

// RemoveGoal removes a site's goal.
func (s *Service) RemoveGoal(ctx context.Context, site Site, goal string) error {
	n, err := s.d.Store.RemoveSiteGoal(ctx, store.RemoveSiteGoalParams{SiteID: site.Row.ID, Name: goal})
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound("site %s has no goal %q; see `dock analytics goals %s`", site.Row.Name, goal, site.Row.Name)
	}
	return nil
}

// Funnels lists a site's funnels.
func (s *Service) Funnels(ctx context.Context, site Site) ([]apitypes.Funnel, error) {
	rows, err := s.d.Store.ListSiteFunnels(ctx, site.Row.ID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Funnel, 0, len(rows))
	for _, r := range rows {
		out = append(out, toFunnel(r))
	}
	return out, nil
}

func toFunnel(r store.SiteFunnel) apitypes.Funnel {
	f := apitypes.Funnel{Name: r.Name}
	_ = json.Unmarshal([]byte(r.Steps), &f.Steps)
	return f
}

// AddFunnel adds a funnel to a site, made by the person named by.
func (s *Service) AddFunnel(ctx context.Context, site Site, req apitypes.CreateFunnelRequest, by string) (apitypes.Funnel, error) {
	if err := checkGoalName(req.Name); err != nil {
		return apitypes.Funnel{}, err
	}
	if len(req.Steps) < 2 || len(req.Steps) > analytics.MaxFunnelSteps {
		return apitypes.Funnel{}, invalid("a funnel has 2 to %d steps", analytics.MaxFunnelSteps)
	}
	for _, st := range req.Steps {
		if err := checkGoalStep(st); err != nil {
			return apitypes.Funnel{}, err
		}
	}
	steps, err := json.Marshal(req.Steps)
	if err != nil {
		return apitypes.Funnel{}, err
	}
	var row store.SiteFunnel
	err = s.d.Store.Tx(ctx, func(q *store.Queries) error {
		funnels, err := q.ListSiteFunnels(ctx, site.Row.ID)
		if err != nil {
			return err
		}
		if len(funnels) >= maxFunnels {
			return conflict("site %s has %d funnels, the most a site can have; remove one first", site.Row.Name, maxFunnels)
		}
		for _, f := range funnels {
			if f.Name == req.Name {
				return conflict("site %s has a funnel named %q", site.Row.Name, req.Name)
			}
		}
		row, err = q.AddSiteFunnel(ctx, store.AddSiteFunnelParams{SiteID: site.Row.ID, Name: req.Name, Steps: string(steps), CreatedBy: by, CreatedAt: now()})
		return err
	})
	if err != nil {
		return apitypes.Funnel{}, err
	}
	return toFunnel(row), nil
}

// RemoveFunnel removes a site's funnel.
func (s *Service) RemoveFunnel(ctx context.Context, site Site, funnel string) error {
	n, err := s.d.Store.RemoveSiteFunnel(ctx, store.RemoveSiteFunnelParams{SiteID: site.Row.ID, Name: funnel})
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound("site %s has no funnel %q; see `dock analytics funnels %s`", site.Row.Name, funnel, site.Row.Name)
	}
	return nil
}

// Funnel counts a funnel's steps over a range: the sessions that
// reached each after the ones before it.
func (s *Service) Funnel(ctx context.Context, site Site, funnel string, q StatsQuery) (apitypes.SiteFunnel, error) {
	row, err := s.d.Store.GetSiteFunnel(ctx, store.GetSiteFunnelParams{SiteID: site.Row.ID, Name: funnel})
	if store.IsNotFound(err) {
		return apitypes.SiteFunnel{}, notFound("site %s has no funnel %q; see `dock analytics funnels %s`", site.Row.Name, funnel, site.Row.Name)
	}
	if err != nil {
		return apitypes.SiteFunnel{}, err
	}
	query, err := s.Query(ctx, site, q)
	if err != nil {
		return apitypes.SiteFunnel{}, err
	}
	f := toFunnel(row)
	out := apitypes.SiteFunnel{Site: site.Row.Name, Name: f.Name, From: query.From, To: query.To, Steps: make([]apitypes.FunnelStep, len(f.Steps))}
	specs := make([]analytics.GoalSpec, len(f.Steps))
	for i, st := range f.Steps {
		out.Steps[i].GoalStep = st
		specs[i] = analytics.GoalSpec{Kind: analytics.GoalKind(st.Kind), Match: st.Match}
	}
	cl := s.d.Host.Client()
	if cl == nil {
		out.StoreError = AnalyticsOff
		return out, nil
	}
	res, err := cl.Funnel(ctx, analytics.FunnelQuery{Query: query, Steps: specs})
	if out.StoreOnline, out.StoreError, err = StoreStatus(err); err != nil || !out.StoreOnline {
		return out, err
	}
	for i, r := range res {
		st := &out.Steps[i]
		st.Sessions, st.Visitors = r.Sessions, r.Visitors
		if res[0].Sessions > 0 {
			st.Conversion = float64(r.Sessions) / float64(res[0].Sessions)
		}
	}
	return out, nil
}
