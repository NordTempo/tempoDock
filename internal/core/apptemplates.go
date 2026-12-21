package core

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/access"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/apptemplates"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/store"
)

// App templates (ADR 0083). A template expands into the services of one
// environment as a project file describes them; using it plans that with
// planEnv, stages it with stageEnv and makes only its services live at
// once, the way a direct `dock service create` is live. It never touches
// other staged changes in the environment. Domains are added before the
// first deploys, so DOCK_PUBLIC_DOMAIN is set in the first release.

func (c *Core) appTemplate(ctx context.Context, orgID int64, name string) (t apptemplates.Template, org bool, err error) {
	if t, ok := builtinTemplate(name); ok {
		return t, false, nil
	}
	row, err := c.store.GetOrgTemplate(ctx, store.GetOrgTemplateParams{OrgID: orgID, Name: name})
	if store.IsNotFound(err) {
		return t, false, notFound("there's no template %q; list them with `dock template list`", name)
	}
	if err != nil {
		return t, false, err
	}
	t, err = apptemplates.Parse([]byte(row.Body))
	if err != nil {
		return t, true, invalid("the organization's template %s doesn't parse: %v. Save it again with `dock template save`", name, err)
	}
	return t, true, nil
}

func builtinTemplate(name string) (apptemplates.Template, bool) {
	cat, err := apptemplates.Catalog()
	if err != nil {
		return apptemplates.Template{}, false
	}
	if t, ok := cat[name]; ok {
		return t, true
	}
	if t, ok := dbtemplates.All[apitypes.Template(name)]; ok {
		return dbAppTemplate(t), true
	}
	return apptemplates.Template{}, false
}

func dbAppTemplate(t dbtemplates.Template) apptemplates.Template {
	name := string(t.Name)
	return apptemplates.Template{
		Name: name, Title: t.Title, Summary: t.Description, Category: "databases", License: t.License,
		Revision: 1, Main: name, Mark: apptemplates.Mark(name),
		Services: []apptemplates.Service{{Name: name, Template: t.Name}},
	}
}

func appTemplateInfo(t apptemplates.Template) apitypes.AppTemplate {
	info := t.Info()
	for i, s := range info.Services {
		if db, ok := dbtemplates.All[s.Template]; ok {
			info.Services[i].Image = cmp.Or(s.Image, db.Image)
			info.Services[i].MemoryMB = cmp.Or(s.MemoryMB, db.MemoryMB)
			info.Services[i].Volumes = append(info.Services[i].Volumes, db.MountPath)
		}
		info.MemoryMB += info.Services[i].MemoryMB
	}
	return info
}

// ListAppTemplates lists the app templates: the organization's own, then
// Dock's apps by title, then the databases. Anyone who sees something of
// the organization may list them (readTemplates).
func (c *Core) ListAppTemplates(ctx context.Context, a Actor) ([]apitypes.AppTemplate, error) {
	if err := a.readTemplates(); err != nil {
		return nil, err
	}
	cat, err := apptemplates.Catalog()
	if err != nil {
		return nil, err
	}
	out, err := c.orgTemplates(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	own := len(out)
	for _, t := range cat {
		out = append(out, appTemplateInfo(t))
	}
	slices.SortFunc(out[own:], func(x, y apitypes.AppTemplate) int {
		return cmp.Compare(strings.ToLower(x.Title), strings.ToLower(y.Title))
	})
	for _, name := range slices.Sorted(maps.Keys(dbtemplates.All)) {
		out = append(out, appTemplateInfo(dbAppTemplate(dbtemplates.All[name])))
	}
	return out, nil
}

func (a Actor) readTemplates() error {
	return a.require(apitypes.ScopeRead, "reading templates")
}

// GetAppTemplate describes one app template.
func (c *Core) GetAppTemplate(ctx context.Context, a Actor, name string) (apitypes.AppTemplate, error) {
	if err := a.readTemplates(); err != nil {
		return apitypes.AppTemplate{}, err
	}
	t, org, err := c.appTemplate(ctx, a.OrgID, name)
	if err != nil {
		return apitypes.AppTemplate{}, err
	}
	info := appTemplateInfo(t)
	info.Org = org
	return info, nil
}

// UseAppTemplate creates a template's services in an environment, or with
// req.Plan says what it would create. Needs deploy (read to plan), like
// creating a service. Every service it names must be new: a name that is
// taken is refused with the --name that avoids it, and a hostname
// another service has with the --domain that does. After the services
// exist, a domain or first deploy that fails is listed in Failed rather
// than undoing them; they deploy like any other service once it's fixed.
// With req.Detach it returns once they exist and their deploys run on.
func (c *Core) UseAppTemplate(ctx context.Context, a Actor, ref EnvRef, name string, req apitypes.UseTemplateRequest) (apitypes.UseTemplateResult, error) {
	out := apitypes.UseTemplateResult{Plan: newPlan(ref.Project), Services: []string{}, Releases: []apitypes.Release{}, Failed: []string{}}
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeDeploy, "using a template")
	if req.Plan {
		es, err = c.envFor(ctx, a, ref, apitypes.ScopeRead, "using a template")
	}
	if err != nil {
		return out, err
	}
	if err := notArchived(es.project); err != nil {
		return out, err
	}
	t, _, err := c.appTemplate(ctx, es.project.OrgID, name)
	if err != nil {
		return out, err
	}
	if t.Private && !req.Plan {
		if err := c.loginSupported(es.env.ServerID); err != nil {
			return out, invalid("%s starts behind a Dock login, and %v", t.Title, err)
		}
	}
	ex, err := t.Expand(es.env.Name, apptemplates.Use{Name: req.Name, Domain: strings.TrimSpace(req.Domain), Inputs: req.Inputs})
	if err != nil {
		return out, invalid("%v", err)
	}
	fe := apitypes.EnvironmentExport{Name: es.env.Name, Kind: apitypes.EnvironmentKind(es.env.Kind), Services: ex.Services}
	values := map[varKey]string{}
	deps := map[string][]string{}
	for _, v := range ex.Values {
		values[varKey{v.Environment, v.Service, v.Key}] = v.Value
	}
	for _, s := range ex.Services {
		out.Services = append(out.Services, s.Name)
		deps[s.Name] = s.DependsOn
	}
	plan := func(q *store.Queries) (*liveEnv, envPlan, error) {
		le, err := loadLiveEnv(ctx, q, c, es.env)
		if err != nil {
			return nil, envPlan{}, err
		}
		for _, s := range ex.Services {
			if le.svcs[s.Name] != nil || le.archived[s.Name] {
				return nil, envPlan{}, conflict("%s already has a service named %s; use the template under another name (--name)", es, s.Name)
			}
		}
		ep, err := c.planEnv(a, fe, le, values, pruning{})

		ep.kept = nil
		for _, m := range ep.manual {

			switch {
			case m.Kind == apitypes.PlanDomain && m.Name == "":
				return nil, ep, invalid("%s's server has no base domain to generate a hostname for %s from; give it a hostname (--domain app.example.com, with an A record to the server), or give the server a base domain with wildcard DNS for every app (`dock server update <server> --base-domain apps.example.com`)", es, ex.Main)
			case m.Kind == apitypes.PlanDomain:
				return nil, ep, errf(apitypes.CodeHostnameTaken, "%s; give %s another hostname with --domain", strings.TrimSuffix(m.Note, "; use another hostname"), ex.Main)
			}
		}
		return le, ep, err
	}
	if req.Plan {
		_, ep, err := plan(c.store.Queries)
		if err != nil {
			return out, err
		}
		addPlan(&out.Plan, ep)
		header := fmt.Sprintf("The %s template (revision %d) for %s, as a project file.\n", t.Title, t.Revision, es) +
			"Its generated secrets are listed in variables without values: set them before deploying.\n"
		if t.Private {
			header += fmt.Sprintf("The template starts %s behind a Dock login, which a project file can't: run `dock access login -s %s` right after applying it.\n", ex.Main, ex.Main)
		}
		file, err := apitypes.ProjectExport{Version: apitypes.ExportVersion, Project: ref.Project, Environments: []apitypes.EnvironmentExport{fe}}.TOMLWith(
			header + "Plan it with `dock apply FILE --plan`.\n")
		out.File = string(file)
		return out, err
	}

	var created []store.Service
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		created = nil
		le, ep, err := plan(q)
		if err != nil {
			return err
		}
		out.Plan = newPlan(ref.Project)
		addPlan(&out.Plan, ep)

		if err := c.stageEnv(ctx, q, nil, es, le, ep); err != nil {
			return err
		}
		svcs, err := q.ListServices(ctx, es.env.ID)
		if err != nil {
			return err
		}
		for _, s := range svcs {
			if !slices.Contains(out.Services, s.Name) || s.Staged != "create" {
				continue
			}

			if _, err := applyPending(ctx, q, es.env.ID, &s.ID); err != nil {
				return err
			}
			if err := q.SetServiceFromTemplate(ctx, store.SetServiceFromTemplateParams{FromTemplate: t.Name, FromTemplateRevision: int64(t.Revision), ID: s.ID}); err != nil {
				return err
			}
			s.Staged, s.FromTemplate, s.FromTemplateRevision = "", t.Name, int64(t.Revision)
			created = append(created, s)
			if t.Private && s.Name == ex.Main {
				key, err := c.box.Seal(access.NewKey(), accessKeyAAD(s.ID))
				if err != nil {
					return err
				}
				if err := q.SetServiceAccess(ctx, store.SetServiceAccessParams{ServiceID: s.ID, Mode: string(apitypes.AccessLogin), Key: key, UpdatedBy: a.Name, UpdatedAt: now()}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	summary := fmt.Sprintf("created %s from the %s template (revision %d)", strings.Join(out.Services, ", "), t.Title, t.Revision)
	if t.Private {
		summary += ", " + ex.Main + " behind a Dock login"
	}
	c.audit(ctx, a, "template.use", &es.project, &es.env, es.String()+"/"+ex.Main, summary)

	chs, err := c.applyCreatedJobs(ctx, a, es, fe, pruning{})
	if err != nil {
		out.Failed = append(out.Failed, fmt.Sprintf("couldn't set the scheduled jobs: %v. Set them with `dock job set`", err))
	}
	out.Plan.Changes = append(out.Plan.Changes, chs...)

	domains, err := c.store.ListEnvironmentStagedDomains(ctx, es.env.ID)
	if err != nil {
		return out, err
	}
	ids := map[int64]bool{}
	for _, s := range created {
		ids[s.ID] = true
	}
	domains = slices.DeleteFunc(domains, func(d store.ListEnvironmentStagedDomainsRow) bool { return !ids[d.ServiceID] })
	var applied apitypes.AppliedChanges
	c.applyStagedDomains(ctx, a, es, domains, &applied)
	out.Failed = append(out.Failed, applied.Failed...)

	rels, failed := c.deployInOrder(ctx, a, es, created, deps, !req.Detach)
	out.Releases = append(out.Releases, rels...)
	out.Failed = append(out.Failed, failed...)
	return out, nil
}

func (c *Core) deployInOrder(ctx context.Context, a Actor, es envScope, svcs []store.Service, deps map[string][]string, wait bool) ([]apitypes.Release, []string) {
	type result struct {
		rels   []apitypes.Release
		failed []string
	}
	res := make(chan result, 1)
	c.goCounted("deploying a template's services", func() {
		var r result
		defer func() {
			if !wait {
				for _, f := range r.failed {
					c.log.Warn("a template's first deploy didn't start", "environment", es.String(), "err", f)
				}
			}
			res <- r
		}()

		finished := map[string]chan bool{}
		for _, s := range firstDeployOrder(svcs, deps) {
			if s.Image == "" && s.Template == "" {
				continue
			}
			for _, d := range deps[s.Name] {
				if ch := finished[d]; ch != nil {
					select {
					case ok := <-ch:
						ch <- ok
					case <-c.ctx.Done():
						return
					}
				}
			}
			ss := svcScope{es, s}
			ch := make(chan bool, 1)
			rel, err := c.startRelease(c.ctx, a, ss, releaseSpec{source: apitypes.SourceImage, done: func(ok bool) { ch <- ok }})
			if err != nil {
				r.failed = append(r.failed, fmt.Sprintf("couldn't deploy %s: %v. Deploy it once that's fixed: dock deploy -s %s -e %s", s.Name, err, s.Name, es.env.Name))
				continue
			}
			finished[s.Name] = ch
			c.audit(c.ctx, a, "release.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("release %d from image %s", rel.Number, rel.ImageRef))
			if rr, err := c.toRelease(c.ctx, ss, rel, false); err == nil {
				r.rels = append(r.rels, rr)
			}
		}
	})
	if !wait {
		return nil, nil
	}
	select {
	case r := <-res:
		return r.rels, r.failed
	case <-ctx.Done():
		return nil, []string{"stopped waiting while the services deploy in order; follow them with `dock status -e " + es.env.Name + "`"}
	}
}
