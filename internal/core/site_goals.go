package core

import (
	"context"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// SiteGoals returns a site's goals with their conversions in a range
// (sites.Service.Goals).
func (c *Core) SiteGoals(ctx context.Context, a Actor, project, name string, q StatsQuery) (apitypes.SiteGoals, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's goals")
	if err != nil {
		return apitypes.SiteGoals{}, err
	}
	return c.sites.Goals(ctx, site, q)
}

// AddSiteGoal adds a goal to a site.
func (c *Core) AddSiteGoal(ctx context.Context, a Actor, project, name string, req apitypes.CreateGoalRequest) (apitypes.Goal, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeDeploy, "adding a goal")
	if err != nil {
		return apitypes.Goal{}, err
	}
	g, err := c.sites.AddGoal(ctx, s.view(), req, a.Name)
	if err != nil {
		return apitypes.Goal{}, err
	}
	c.audit(ctx, a, "analytics.goal_add", &s.project, &s.env, s.site.Name, "goal "+g.Name+": "+g.Kind+" "+g.Match)
	return g, nil
}

// RemoveSiteGoal removes a site's goal.
func (c *Core) RemoveSiteGoal(ctx context.Context, a Actor, project, name, goal string) error {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeDeploy, "removing a goal")
	if err != nil {
		return err
	}
	if err := c.sites.RemoveGoal(ctx, s.view(), goal); err != nil {
		return err
	}
	c.audit(ctx, a, "analytics.goal_remove", &s.project, &s.env, s.site.Name, "goal "+goal)
	return nil
}

// SiteFunnels lists a site's funnels.
func (c *Core) SiteFunnels(ctx context.Context, a Actor, project, name string) ([]apitypes.Funnel, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's funnels")
	if err != nil {
		return nil, err
	}
	return c.sites.Funnels(ctx, site)
}

// AddSiteFunnel adds a funnel to a site.
func (c *Core) AddSiteFunnel(ctx context.Context, a Actor, project, name string, req apitypes.CreateFunnelRequest) (apitypes.Funnel, error) {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeDeploy, "adding a funnel")
	if err != nil {
		return apitypes.Funnel{}, err
	}
	f, err := c.sites.AddFunnel(ctx, s.view(), req, a.Name)
	if err != nil {
		return apitypes.Funnel{}, err
	}
	c.audit(ctx, a, "analytics.funnel_add", &s.project, &s.env, s.site.Name, "funnel "+f.Name)
	return f, nil
}

// RemoveSiteFunnel removes a site's funnel.
func (c *Core) RemoveSiteFunnel(ctx context.Context, a Actor, project, name, funnel string) error {
	s, err := c.loadSite(ctx, a, project, name, apitypes.ScopeDeploy, "removing a funnel")
	if err != nil {
		return err
	}
	if err := c.sites.RemoveFunnel(ctx, s.view(), funnel); err != nil {
		return err
	}
	c.audit(ctx, a, "analytics.funnel_remove", &s.project, &s.env, s.site.Name, "funnel "+funnel)
	return nil
}

// SiteFunnel counts a funnel's steps over a range
// (sites.Service.Funnel).
func (c *Core) SiteFunnel(ctx context.Context, a Actor, project, name, funnel string, q StatsQuery) (apitypes.SiteFunnel, error) {
	site, err := c.readSite(ctx, a, project, name, "reading a site's funnels")
	if err != nil {
		return apitypes.SiteFunnel{}, err
	}
	return c.sites.Funnel(ctx, site, funnel, q)
}
