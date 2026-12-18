package core

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/store"
)

type ignoreWhere struct {
	use     vulns.Use
	project *store.Project
	env     *store.Environment
	service string
}

// String is the place in words.
func (w ignoreWhere) String() string {
	switch {
	case w.env != nil:
		return serviceKey(w.project.Name, w.env.Name, w.service)
	case w.project != nil:
		return "every service of " + w.project.Name
	}
	return "the whole organization"
}

func (c *Core) ignorePlace(ctx context.Context, a Actor, scope apitypes.IgnoreScope, ref ServiceRef) (ignoreWhere, error) {
	switch scope {
	case apitypes.IgnoreService, "":
		if ref.Project == "" || ref.Environment == "" || ref.Service == "" {
			return ignoreWhere{}, invalid("name the service to ignore it in (project, environment and service), or ignore it for the project or the organization")
		}
		ss, err := c.loadService(ctx, a.OrgID, ref)
		if err != nil {
			return ignoreWhere{}, err
		}
		return ignoreWhere{use: vulns.Use{Project: ss.project.ID, Service: ss.svc.ID}, project: &ss.project, env: &ss.env, service: ss.svc.Name}, nil
	case apitypes.IgnoreProject:
		if ref.Project == "" {
			return ignoreWhere{}, invalid("name the project to ignore it in")
		}
		p, err := c.loadProject(ctx, a.OrgID, ref.Project)
		if err != nil {
			return ignoreWhere{}, err
		}
		return ignoreWhere{use: vulns.Use{Project: p.ID}, project: &p}, nil
	case apitypes.IgnoreOrg:
		return ignoreWhere{}, nil
	}
	return ignoreWhere{}, invalid("scope %q isn't one of service, project, org", scope)
}

func (c *Core) ignorePlaceOf(ctx context.Context, g store.VulnIgnore) (ignoreWhere, error) {
	switch {
	case g.ServiceID != 0:
		ss, err := c.scopeOf(ctx, g.ServiceID)
		if err != nil {
			return ignoreWhere{}, err
		}
		return ignoreWhere{use: vulns.Use{Project: ss.project.ID, Service: ss.svc.ID}, project: &ss.project, env: &ss.env, service: ss.svc.Name}, nil
	case g.ProjectID != 0:
		p, err := c.store.GetProject(ctx, g.ProjectID)
		if err != nil {
			return ignoreWhere{}, err
		}
		return ignoreWhere{use: vulns.Use{Project: p.ID}, project: &p}, nil
	}
	return ignoreWhere{}, nil
}

func (c *Core) ignoreAccess(ctx context.Context, a Actor, w ignoreWhere, action string) error {
	switch {
	case w.env != nil:
		if err := a.requireScope(apitypes.ScopeDeploy, action); err != nil {
			return err
		}
		return a.checkEnv(apitypes.ScopeDeploy, action, *w.project, *w.env)
	case w.project != nil:
		if err := a.checkProject(apitypes.ScopeDeploy, action, *w.project); err != nil {
			return err
		}
		return c.checkProjectLocks(ctx, a, *w.project, action)
	}
	return a.requireUnlimited(apitypes.ScopeAdmin, action+" in the whole organization")
}

// IgnoreVulnerability ignores a vulnerability where the request says,
// for its days (90 by default) or, for admins, always. Its findings stop
// counting at once: nothing is scanned again, and open alerts about it
// close.
func (c *Core) IgnoreVulnerability(ctx context.Context, a Actor, req apitypes.IgnoreVulnRequest) (apitypes.VulnIgnore, error) {
	const action = "ignoring a vulnerability"
	vuln, pkg, reason := strings.TrimSpace(req.Vulnerability), strings.TrimSpace(req.Package), strings.TrimSpace(req.Reason)
	switch {
	case vuln == "" || strings.ContainsAny(vuln, " \t\n"):
		return apitypes.VulnIgnore{}, invalid("name the vulnerability by its ID, like CVE-2026-22451")
	case reason == "":
		return apitypes.VulnIgnore{}, invalid("say why %s doesn't matter here: the reason is what the next person reads", vuln)
	case req.Always && req.Days != 0:
		return apitypes.VulnIgnore{}, invalid("give days or always, not both")
	case req.Days < 0 || req.Days > 365:
		return apitypes.VulnIgnore{}, invalid("an ignore holds 1 to 365 days; an admin can make one for good with always")
	}
	if err := a.require(apitypes.ScopeRead, action); err != nil {
		return apitypes.VulnIgnore{}, err
	}
	where, err := c.ignorePlace(ctx, a, req.Scope, ServiceRef{req.Project, req.Environment, req.Service})
	if err != nil {
		return apitypes.VulnIgnore{}, err
	}
	if err := c.ignoreAccess(ctx, a, where, action); err != nil {
		return apitypes.VulnIgnore{}, err
	}
	var expires *int64
	until := "always"
	if req.Always {
		if err := a.require(apitypes.ScopeAdmin, "ignoring a vulnerability for good"); err != nil {
			return apitypes.VulnIgnore{}, err
		}
	} else {
		days := cmp.Or(req.Days, vulns.IgnoreDays)
		at := now().Add(time.Duration(days) * 24 * time.Hour)
		expires, until = new(at.Unix()), at.Format("2006-01-02")
	}
	row, err := c.store.UpsertVulnIgnore(ctx, store.UpsertVulnIgnoreParams{
		OrgID: a.OrgID, ProjectID: where.use.Project, ServiceID: where.use.Service, VulnID: vuln, Package: pkg,
		Reason: reason, ExpiresAt: expires, CreatedBy: a.Name, CreatedAt: now().Unix(),
	})
	if err != nil {
		return apitypes.VulnIgnore{}, err
	}
	if _, err := c.vulns.Prune(ctx); err != nil {
		c.log.Warn("delete expired ignores", "err", err)
	}
	in := ""
	if pkg != "" {
		in = " in " + pkg
	}
	c.audit(ctx, a, "vulns.ignore", where.project, where.env, vuln, fmt.Sprintf("ignored %s%s for %s until %s: %s", vuln, in, where, until, reason))
	c.vulns.Recheck(ctx, a.OrgID)
	return where.named(row), nil
}

// ListVulnIgnores is every ignore of the org, newest first, expired ones
// for 30 days: the Ignores page and `dock vulns ignores`. A token limited
// to a project sees the org's and its project's. Scope: read.
func (c *Core) ListVulnIgnores(ctx context.Context, a Actor) (apitypes.VulnIgnores, error) {
	if err := a.require(apitypes.ScopeRead, "reading ignores"); err != nil {
		return apitypes.VulnIgnores{}, err
	}
	rows, err := c.store.ListVulnIgnores(ctx, store.ListVulnIgnoresParams{OrgID: a.OrgID, Cutoff: new(now().Add(-vulns.KeepExpired).Unix())})
	if err != nil {
		return apitypes.VulnIgnores{}, err
	}
	out := apitypes.VulnIgnores{Ignores: make([]apitypes.VulnIgnore, 0, len(rows))}
	for _, r := range rows {
		if r.ProjectID != 0 && !a.canSee(a.OrgID, r.ProjectID, r.EnvironmentID) {
			continue
		}
		out.Ignores = append(out.Ignores, vulns.RowToAPI(r))
	}
	return out, nil
}

// RemoveVulnIgnore stops ignoring: the findings count again. It takes
// what making the ignore took.
func (c *Core) RemoveVulnIgnore(ctx context.Context, a Actor, id int64) error {
	const action = "removing an ignore"
	if err := a.require(apitypes.ScopeRead, action); err != nil {
		return err
	}
	missing := notFound("ignore %d not found; `dock vulns ignores` lists them", id)
	g, err := c.store.GetVulnIgnore(ctx, id)
	if store.IsNotFound(err) || err == nil && g.OrgID != a.OrgID {
		return missing
	}
	if err != nil {
		return err
	}
	where, err := c.ignorePlaceOf(ctx, g)
	if err != nil {
		return err
	}
	if where.project != nil && !a.canSee(a.OrgID, where.project.ID, envID(where.env)) {
		return missing
	}
	if err := c.ignoreAccess(ctx, a, where, action); err != nil {
		return err
	}
	if err := c.store.DeleteVulnIgnore(ctx, id); err != nil {
		return err
	}
	c.audit(ctx, a, "vulns.unignore", where.project, where.env, g.VulnID, fmt.Sprintf("stopped ignoring %s for %s", g.VulnID, where))
	return nil
}

func envID(e *store.Environment) int64 {
	if e == nil {
		return 0
	}
	return e.ID
}

func (w ignoreWhere) named(g store.VulnIgnore) apitypes.VulnIgnore {
	var project, env string
	if w.project != nil {
		project = w.project.Name
	}
	if w.env != nil {
		env = w.env.Name
	}
	return vulns.ToAPI(g, project, env, w.service)
}
