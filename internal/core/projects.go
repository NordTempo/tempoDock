package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// EnvRef names an environment.
type EnvRef struct{ Project, Environment string }

// ServiceRef names a service.
type ServiceRef struct{ Project, Environment, Service string }

// Env returns the service's environment reference.
func (r ServiceRef) Env() EnvRef { return EnvRef{r.Project, r.Environment} }

func (r ServiceRef) String() string { return r.Project + "/" + r.Environment + "/" + r.Service }

type envScope struct {
	project store.Project
	env     store.Environment
}

type svcScope struct {
	envScope
	svc store.Service
}

func (s envScope) String() string { return s.project.Name + "/" + s.env.Name }

func (s svcScope) String() string { return s.envScope.String() + "/" + s.svc.Name }

// public is the environment as core's packages take it.
func (s envScope) public() scope.Env { return scope.Env{Project: s.project, Env: s.env} }

// public is the service as core's packages take it.
func (s svcScope) public() scope.Service {
	return scope.Service{Project: s.project, Env: s.env, Svc: s.svc}
}

// privateScope is s as core works with it, the reverse of public.
func privateScope(s scope.Service) svcScope {
	return svcScope{envScope{s.Project, s.Env}, s.Svc}
}

var nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

func validName(kind, name string) error {
	if !nameRe.MatchString(name) {
		return invalid("%s name %q must be 1-32 lowercase letters, digits or dashes, not starting or ending with a dash", kind, name)
	}
	if kind == "environment" && slices.Contains(reservedEnvironmentNames, name) {
		return invalid("%q is the address of a project's page in the web UI; pick another environment name", name)
	}
	return nil
}

var (
	reservedOrgSlugs         = []string{"access", "account", "api", "assets", "cli-login", "console", "fonts", "invite", "invite-only", "login", "no-org"}
	reservedProjectNames     = []string{"activity", "alerts", "analytics", "audit", "databases", "errors", "help", "images", "inbox", "requests", "settings", "status", "status-pages", "tokens"}
	reservedEnvironmentNames = []string{"compare", "settings"}
)

func (c *Core) loadProject(ctx context.Context, orgID int64, name string) (store.Project, error) {
	p, err := c.store.GetProjectByName(ctx, store.GetProjectByNameParams{OrgID: orgID, Name: name})
	if store.IsNotFound(err) {
		return p, notFound("project %q not found", name)
	}
	return p, err
}

func (c *Core) loadEnv(ctx context.Context, orgID int64, ref EnvRef) (envScope, error) {
	p, err := c.loadProject(ctx, orgID, ref.Project)
	if err != nil {
		return envScope{}, err
	}
	e, err := c.store.GetEnvironmentByName(ctx, store.GetEnvironmentByNameParams{ProjectID: p.ID, Name: ref.Environment})
	if store.IsNotFound(err) {
		return envScope{}, notFound("environment %q not found in project %s", ref.Environment, p.Name)
	}
	return envScope{p, e}, err
}

func (c *Core) loadService(ctx context.Context, orgID int64, ref ServiceRef) (svcScope, error) {
	es, err := c.loadEnv(ctx, orgID, ref.Env())
	if err != nil {
		return svcScope{}, err
	}
	s, err := c.store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: es.env.ID, Name: ref.Service})
	if store.IsNotFound(err) {
		return svcScope{}, notFound("service %q not found in %s", ref.Service, es)
	}
	return svcScope{es, s}, err
}

func (c *Core) projectFor(ctx context.Context, a Actor, name string, need apitypes.Scope, action string) (store.Project, error) {

	if err := a.requireOnly(need, action); err != nil {
		return store.Project{}, err
	}
	p, err := c.loadProject(ctx, a.OrgID, name)
	if err != nil {
		return p, err
	}
	return p, a.checkProject(need, action, p)
}

func (c *Core) envFor(ctx context.Context, a Actor, ref EnvRef, need apitypes.Scope, action string) (envScope, error) {
	if err := a.requireScope(need, action); err != nil {
		return envScope{}, err
	}
	es, err := c.loadEnv(ctx, a.OrgID, ref)
	if err != nil {
		return es, err
	}
	return es, a.checkEnv(need, action, es.project, es.env)
}

func (c *Core) serviceFor(ctx context.Context, a Actor, ref ServiceRef, need apitypes.Scope, action string) (svcScope, error) {
	if err := a.requireScope(need, action); err != nil {
		return svcScope{}, err
	}
	ss, err := c.loadService(ctx, a.OrgID, ref)
	if CodeOf(err) == apitypes.CodeNotFound {
		return ss, c.whereItWent(ctx, a, ref, err)
	}
	if err != nil {
		return ss, err
	}
	err = a.checkEnv(need, action, ss.project, ss.env)
	if le, ok := errors.AsType[*LockedError](err); ok {
		le.Service = ss.svc.Name
	}
	return ss, err
}

// whereItWent is notFound, or the name that ref's service has now when the
// actor may read its environment.
func (c *Core) whereItWent(ctx context.Context, a Actor, ref ServiceRef, notFoundErr error) error {
	es, err := c.loadEnv(ctx, a.OrgID, ref.Env())
	if err != nil || a.checkEnv(apitypes.ScopeRead, "reading a service", es.project, es.env) != nil {
		return notFoundErr
	}
	places, err := c.store.ListEnvironmentPlaces(ctx, &es.env.ID)
	if err != nil {
		return err
	}
	for _, p := range slices.Backward(places) {
		if p.Name != ref.Service || p.EnvironmentID == nil || *p.EnvironmentID != es.env.ID {
			continue
		}
		s, err := c.store.GetService(ctx, p.ServiceID)
		if err != nil {
			return err
		}
		if s.EnvironmentID == es.env.ID {
			return notFound("service %q of %s is called %q now", ref.Service, es, s.Name)
		}
		there, err := c.envByID(ctx, s.EnvironmentID)
		if err != nil {
			return err
		}
		if a.checkEnv(apitypes.ScopeRead, "reading a service", there.project, there.env) != nil {
			return notFound("service %q of %s moved to another project", ref.Service, es)
		}
		return notFound("service %q of %s moved: it is %q in %s now", ref.Service, es, s.Name, there)
	}
	return notFoundErr
}

// ListProjects returns the projects the actor can see; archived ones only
// with archived. Shared databases are in ListDatabases instead, until they
// are archived.
func (c *Core) ListProjects(ctx context.Context, a Actor, archived bool) ([]apitypes.Project, error) {
	if err := a.require(apitypes.ScopeRead, "listing projects"); err != nil {
		return nil, err
	}
	rows, err := c.store.ListProjects(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	out := []apitypes.Project{}
	for _, p := range rows {
		if p.ArchivedAt == nil && p.Kind == string(apitypes.ProjectDatabase) {
			continue
		}
		if a.seesProject(p.ID) && (archived || p.ArchivedAt == nil) {
			out = append(out, toProject(p))
		}
	}
	return out, nil
}

// ArchiveProject archives a project and every service in it, the same
// non-destructive way as ArchiveService: routes removed, containers stopped
// in the background, volumes and history kept. Its environments' networks
// go once their containers are stopped (removeNetworks). The project is
// hidden from lists and gets no new environments or services. Refused
// while any of its services is deploying, or an environment switches to
// another server.
func (c *Core) ArchiveProject(ctx context.Context, a Actor, name string) (apitypes.Project, error) {
	p, err := c.projectFor(ctx, a, name, apitypes.ScopeAdmin, "archiving a project")
	if err != nil {
		return apitypes.Project{}, err
	}
	if err := c.checkProjectLocks(ctx, a, p, "archiving a project"); err != nil {
		return apitypes.Project{}, err
	}
	var done []archivedService
	var envs []store.Environment
	already := false
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if p, err = q.GetProject(ctx, p.ID); err != nil {
			return err
		}
		if already = p.ArchivedAt != nil; already {
			return nil
		}
		if envs, err = q.ListEnvironments(ctx, p.ID); err != nil {
			return err
		}
		for _, e := range envs {
			if err := notSwitching(ctx, q, envScope{p, e}, "archive the project"); err != nil {
				return err
			}
		}
		svcs, err := q.ListProjectServices(ctx, p.ID)
		if err != nil {
			return err
		}
		for _, s := range svcs {
			i := slices.IndexFunc(envs, func(e store.Environment) bool { return e.ID == s.EnvironmentID })
			if i < 0 {
				continue
			}
			as, ok, err := archiveTx(ctx, q, svcScope{envScope{p, envs[i]}, s})
			if err != nil {
				return err
			}
			if ok {
				done = append(done, as)
			}
		}
		n := now()
		p.ArchivedAt = &n
		return q.ArchiveProject(ctx, store.ArchiveProjectParams{ArchivedAt: &n, ID: p.ID})
	})
	if err != nil || already {
		return toProject(p), err
	}
	c.endOrphanedRequests(ctx)
	notes, stopped := c.finishArchive(ctx, done)
	notes = append(notes, c.removeNetworks(ctx, p, envs, done, stopped)...)
	c.regUpkeep.MaybePrune()
	c.audit(ctx, a, "project.archive", &p, nil, p.Name, archiveSummary(fmt.Sprintf("archived project and its %d services; volumes kept", len(done)), notes))
	out := toProject(p)
	out.ArchiveNotes = notes
	return out, nil
}

func (c *Core) removeNetworks(ctx context.Context, p store.Project, envs []store.Environment, done []archivedService, stopped *sync.WaitGroup) []string {
	c.dropConnections(ctx, envs)
	deployed := map[int64]bool{}
	for _, as := range done {
		deployed[as.env.ID] = deployed[as.env.ID] || as.active != nil
	}
	links := map[int64]serverLink{}
	left := map[int64][]string{}
	var online []envScope
	for _, e := range envs {
		if _, ok := links[e.ServerID]; !ok {
			links[e.ServerID] = c.linkOf(ctx, System, e.ServerID)
		}
		es := envScope{p, e}
		switch {
		case links[e.ServerID].status == apitypes.ServerOnline:
			online = append(online, es)
		case deployed[e.ID]:
			left[e.ServerID] = append(left[e.ServerID], es.public().Network())
		}
	}
	var notes []string
	for _, id := range slices.Sorted(maps.Keys(left)) {
		link, nets := links[id], left[id]
		what, it := "network", "it"
		if len(nets) > 1 {
			what, it = "networks", "them"
		}
		notes = append(notes, fmt.Sprintf("the server is %s: its %s %s stayed; a platform operator can remove %s on that machine with `docker network rm %s`",
			link.status, what, strings.Join(nets, ", "), it, strings.Join(nets, " ")))
	}
	if len(online) == 0 {
		return notes
	}
	c.wg.Add(1)
	c.goCaught("removing an archived project's networks", func() {
		defer c.wg.Done()
		stopped.Wait()
		for _, es := range online {
			rt := c.connected(es.env.ServerID)
			if rt == nil {
				continue
			}
			name := es.public().Network()
			labels := node.Labels{ControlPlane: c.install, Project: strconv.FormatInt(p.ID, 10), Environment: strconv.FormatInt(es.env.ID, 10)}
			if err := rt.RemoveNetwork(c.ctx, name, labels); err != nil && !errors.Is(err, node.ErrNotFound) {
				c.log.Warn("remove the network of an archived environment", "network", name, "server", es.env.ServerID, "err", err)
			}
		}
	})
	return notes
}

func notArchived(p store.Project) error {
	if p.ArchivedAt != nil {
		return invalid("project %s is archived", p.Name)
	}
	return nil
}

func archivedName(p store.Project) error {
	return conflict("project %s is archived and keeps its name; pick another name, or an admin of the organization can delete the archived one for good (`dock project delete %s`)", p.Name, p.Name)
}

// projectNameTaken says what holds a project's name, to an actor who may
// see it: an archived project and a shared database aren't in the list of
// projects, so "already exists" alone would read as wrong.
func projectNameTaken(ctx context.Context, q *store.Queries, a Actor, name string) error {
	p, err := q.GetProjectByName(ctx, store.GetProjectByNameParams{OrgID: a.OrgID, Name: name})
	if err == nil && a.seesProject(p.ID) {
		switch {
		case p.ArchivedAt != nil:
			return archivedName(p)
		case p.Kind == string(apitypes.ProjectDatabase):
			return conflict("a shared database is named %s; pick another name", name)
		}
	}
	return conflict("project %q already exists; pick another name", name)
}

func (c *Core) notMoving(ctx context.Context, es envScope, what string) error {
	return notMovingIn(ctx, c.store.Queries, es, what)
}

// notMovingIn is notMoving inside q's transaction.
func notMovingIn(ctx context.Context, q *store.Queries, es envScope, what string) error {
	m, err := q.GetOpenEnvironmentMove(ctx, es.env.ID)
	switch {
	case err == nil:
		return moving(m, es, what)
	case store.IsNotFound(err):
		return nil
	default:
		return err
	}
}

// moving refuses what in es while m runs. A drain waits for a move of
// services, which ends in seconds.
func moving(m store.EnvironmentMove, es envScope, what string) error {
	if m.ToEnvironmentID != nil {
		return busy("services move out of %s or into it; %s once that ends", es, what)
	}
	return conflict("%s is moving to another server; %s once the move ends (`dock env move %s --status`)", es, what, es.env.Name)
}

// notSwitching refuses what in q's transaction while a move may still start
// es's services, on either server. One that only cleans up on the old server
// goes on beside it: that server may be gone for good.
func notSwitching(ctx context.Context, q *store.Queries, es envScope, what string) error {
	m, err := q.GetOpenEnvironmentMove(ctx, es.env.ID)
	if err == nil && !moveBeforeSwitch(apitypes.MoveStep(m.Step)) {
		return nil
	}
	return notMovingIn(ctx, q, es, what)
}

// notShared refuses what a shared database's project can't do: it holds
// the database and nothing else. action completes "can't ... main".
func notShared(p store.Project, action string) error {
	if p.Kind == string(apitypes.ProjectDatabase) {
		return invalid("can't %s %s: it is a shared database, which holds nothing else", action, p.Name)
	}
	return nil
}

// GetProject returns one project.
func (c *Core) GetProject(ctx context.Context, a Actor, name string) (apitypes.Project, error) {
	p, err := c.projectFor(ctx, a, name, apitypes.ScopeRead, "reading a project")
	return toProject(p), err
}

// CreateProject creates a project with the environments asked for, each
// one of the org's; without any, `production`.
func (c *Core) CreateProject(ctx context.Context, a Actor, req apitypes.CreateProjectRequest) (apitypes.Project, error) {
	envs, err := c.newProjectEnvs(ctx, a, req.Environments)
	if err != nil {
		return apitypes.Project{}, err
	}
	return c.createProject(ctx, a, req.Name, envs)
}

// newProjectEnvs checks that the actor may create a project and returns
// the environments of those names, `production` without any.
func (c *Core) newProjectEnvs(ctx context.Context, a Actor, names []string) ([]newEnv, error) {
	if err := a.requireUnlimited(apitypes.ScopeDeploy, "creating a project"); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return []newEnv{{name: "production", kind: apitypes.KindProduction}}, nil
	}
	envs := make([]newEnv, len(names))
	for i, name := range names {
		kind, err := c.kindFor(ctx, a.OrgID, name, "")
		if err != nil {
			return nil, err
		}
		envs[i] = newEnv{name: name, kind: kind}
	}
	return envs, nil
}

func (c *Core) createProject(ctx context.Context, a Actor, name string, envs []newEnv) (apitypes.Project, error) {
	var p store.Project
	err := c.placeTx(ctx, func(q *store.Queries, week *weekMemory) (err error) {
		p, _, err = c.createProjectIn(ctx, q, week, a, name, envs)
		return err
	})
	if err != nil {
		return apitypes.Project{}, err
	}
	c.auditProject(ctx, a, p, envs)
	return toProject(p), nil
}

// createProjectIn is createProject in q, for a caller that creates more
// with it (in placeTx) and then says so with auditProject.
func (c *Core) createProjectIn(ctx context.Context, q *store.Queries, week *weekMemory, a Actor, name string, envs []newEnv) (store.Project, []store.Environment, error) {
	if err := validProjectName(name); err != nil {
		return store.Project{}, nil, err
	}
	p, err := q.CreateProject(ctx, store.CreateProjectParams{OrgID: a.OrgID, Name: name})
	if store.IsUnique(err) {
		return p, nil, projectNameTaken(ctx, q, a, name)
	}
	if err != nil {
		return p, nil, err
	}
	made := make([]store.Environment, len(envs))
	for i, e := range envs {
		if slices.ContainsFunc(envs[:i], func(x newEnv) bool { return x.name == e.name }) {
			return p, nil, invalid("environment %s is named twice", e.name)
		}
		if made[i], err = c.createEnv(ctx, q, week, p, e); err != nil {
			return p, nil, err
		}
	}
	return p, made, nil
}

func (c *Core) auditProject(ctx context.Context, a Actor, p store.Project, envs []newEnv) {
	names := make([]string, len(envs))
	for i, e := range envs {
		names[i] = e.name
	}
	c.audit(ctx, a, "project.create", &p, nil, p.Name, "created project "+p.Name+" with "+plural(len(names), "environment")+" "+strings.Join(names, ", "))
}

// createEnv places and creates an environment; call it in placeTx, so the
// placement and the environment are recorded together. A
// production environment starts locked when its org says so (ADR 0044).
func (c *Core) createEnv(ctx context.Context, q *store.Queries, week *weekMemory, p store.Project, n newEnv) (store.Environment, error) {
	serverID, err := c.placeEnvironment(ctx, q, week, p, n)
	if err != nil {
		return store.Environment{}, err
	}
	e, err := q.CreateEnvironment(ctx, store.CreateEnvironmentParams{ProjectID: p.ID, Name: n.name, Kind: string(n.kind), ServerID: serverID})
	if err != nil || n.kind != apitypes.KindProduction {
		return e, err
	}
	o, err := q.GetOrg(ctx, p.OrgID)
	if err != nil || o.LockProduction == 0 {
		return e, err
	}
	return q.SetEnvironmentLock(ctx, store.SetEnvironmentLockParams{LockedAt: new(now()), LockedBy: "organization setting", LockReason: "new production environments start locked", ID: e.ID})
}

// ListEnvironments returns a project's environments the actor can see,
// preview environments with their pull request; archived ones (closed
// previews) are left out.
func (c *Core) ListEnvironments(ctx context.Context, a Actor, project string) ([]apitypes.Environment, error) {
	p, err := c.projectFor(ctx, a, project, apitypes.ScopeRead, "listing environments")
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListEnvironments(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	servers, err := c.serverRows(ctx)
	if err != nil {
		return nil, err
	}
	prs, err := c.previewEnvironments(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	out := []apitypes.Environment{}
	for _, e := range rows {
		if a.canSee(p.OrgID, p.ID, e.ID) {
			env := c.toEnvironment(a, p, e, servers[e.ServerID])
			env.Preview = prs[e.ID]
			out = append(out, env)
		}
	}
	return out, nil
}

// GetEnvironment returns one environment.
func (c *Core) GetEnvironment(ctx context.Context, a Actor, ref EnvRef) (apitypes.Environment, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeRead, "reading an environment")
	if err != nil {
		return apitypes.Environment{}, err
	}
	srv, err := c.store.GetServer(ctx, es.env.ServerID)
	if err != nil {
		return apitypes.Environment{}, err
	}
	out := c.toEnvironment(a, es.project, es.env, srv)
	if pv, err := c.store.GetPreviewByEnvironment(ctx, es.env.ID); err == nil {
		out.Preview = &apitypes.PullRequestRef{Repo: pv.Repo, Number: pv.Number, Title: pv.Title, Author: pv.Author, URL: pullURL(pv.Repo, pv.Number)}
	} else if !store.IsNotFound(err) {
		return out, err
	}
	return out, nil
}

// CreateEnvironment creates an environment and places it on a server:
// req.Server when an operator chose one, otherwise automatically.
func (c *Core) CreateEnvironment(ctx context.Context, a Actor, project string, req apitypes.CreateEnvironmentRequest) (apitypes.Environment, error) {
	p, err := c.projectFor(ctx, a, project, apitypes.ScopeDeploy, "creating an environment")
	if err != nil {
		return apitypes.Environment{}, err
	}
	if err := notArchived(p); err != nil {
		return apitypes.Environment{}, err
	}
	if err := notShared(p, "add an environment to"); err != nil {
		return apitypes.Environment{}, err
	}
	if err := validName("environment", req.Name); err != nil {
		return apitypes.Environment{}, err
	}
	kind, err := c.kindFor(ctx, p.OrgID, req.Name, req.Kind)
	if err != nil {
		return apitypes.Environment{}, err
	}
	if err := c.mayChooseServer(a, req.Server); err != nil {
		return apitypes.Environment{}, err
	}
	var e store.Environment
	err = c.placeTx(ctx, func(q *store.Queries, week *weekMemory) error {
		e, err = c.createEnv(ctx, q, week, p, newEnv{name: req.Name, kind: kind, server: req.Server})
		return err
	})
	if store.IsUnique(err) {
		return apitypes.Environment{}, conflict("environment %q already exists in project %s", req.Name, p.Name)
	}
	if err != nil {
		return apitypes.Environment{}, err
	}
	srv, err := c.store.GetServer(ctx, e.ServerID)
	if err != nil {
		return apitypes.Environment{}, err
	}
	c.audit(ctx, a, "environment.create", &p, &e, p.Name+"/"+e.Name, fmt.Sprintf("created %s environment", kindWords(kind)))
	return c.toEnvironment(a, p, e, srv), nil
}

func (c *Core) serverNames(ctx context.Context) (map[int64]string, error) {
	rows, err := c.serverRows(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[int64]string, len(rows))
	for id, s := range rows {
		m[id] = s.Name
	}
	return m, nil
}

func (c *Core) serverNamesFor(ctx context.Context, a Actor) (map[int64]string, error) {
	if !a.seesServers() {
		return map[int64]string{}, nil
	}
	return c.serverNames(ctx)
}

func (c *Core) serverRows(ctx context.Context) (map[int64]store.Server, error) {
	rows, err := c.store.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[int64]store.Server, len(rows))
	for _, s := range rows {
		m[s.ID] = s
	}
	return m, nil
}

func toProject(p store.Project) apitypes.Project {
	return apitypes.Project{ID: p.ID, Name: p.Name, Kind: apitypes.ProjectKind(p.Kind), CreatedAt: p.CreatedAt, ArchivedAt: p.ArchivedAt}
}

func (c *Core) toEnvironment(a Actor, p store.Project, e store.Environment, srv store.Server) apitypes.Environment {
	return apitypes.Environment{
		ID: e.ID, Project: p.Name, Name: e.Name, Kind: apitypes.EnvironmentKind(e.Kind), Server: a.serverName(srv.Name),
		ServerStatus: c.serverStatus(srv), ServerUpdating: c.updates.Updating(srv.ID), GeneratesDomains: c.ingressOf(srv).baseDomain != "", CreatedAt: e.CreatedAt, Lock: envLock(e), Sleep: c.envSleep(e),
	}
}

func validProjectName(name string) error {
	if err := validName("project", name); err != nil {
		return err
	}
	if slices.Contains(reservedProjectNames, name) {
		return invalid("%q is the address of a page in the web UI; pick another project name", name)
	}
	return nil
}

// GetProjectByID resolves a stable identity for linked clients after a rename.
func (c *Core) GetProjectByID(ctx context.Context, a Actor, id int64) (apitypes.Project, error) {
	if err := a.require(apitypes.ScopeRead, "reading a project"); err != nil {
		return apitypes.Project{}, err
	}
	p, err := c.store.GetProject(ctx, id)
	if store.IsNotFound(err) || (err == nil && p.OrgID != a.OrgID) {
		return apitypes.Project{}, notFound("project %d not found; link this directory again with `dock link`", id)
	}
	if err == nil {
		err = a.checkProject(apitypes.ScopeRead, "reading a project", p)
	}
	return toProject(p), err
}

// RenameEnvironment changes only an environment's name and address, to
// another of the org's environments. Its ID,
// kind, running services, domains and release snapshots stay unchanged. It
// takes an admin of the whole project, and refuses a preview and an
// environment that is deploying, moving or being deleted, whose work in
// progress goes by the name it started with. Access requests waiting for it
// end: their calls name it as it was.
func (c *Core) RenameEnvironment(ctx context.Context, a Actor, ref EnvRef, req apitypes.RenameEnvironmentRequest) (apitypes.Environment, error) {
	const action = "renaming an environment"
	if _, err := c.projectFor(ctx, a, ref.Project, apitypes.ScopeAdmin, action); err != nil {
		return apitypes.Environment{}, err
	}
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeAdmin, action)
	if err != nil {
		return apitypes.Environment{}, err
	}
	if err := validName("environment", req.Name); err != nil {
		return apitypes.Environment{}, err
	}
	switch {
	case req.ID != 0 && req.ID != es.env.ID:
		return apitypes.Environment{}, conflict("environment %s is another environment now; refresh it before renaming", es)
	case es.env.Preview:
		return apitypes.Environment{}, invalid("%s is a preview environment, named after its pull request; it can't be renamed", es)
	}
	if err := notArchived(es.project); err != nil {
		return apitypes.Environment{}, err
	}
	if req.Name == es.env.Name {
		return c.GetEnvironment(ctx, a, ref)
	}
	c.renameMu.Lock()
	defer c.renameMu.Unlock()

	unlock := c.alerting.Exclusive()
	var renamed []store.Alert
	var ended []store.AccessRequest
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if _, deleting := c.envDeletes.Load(es.project.ID); deleting {
			return busy("an environment of project %s is being deleted; rename %s once that finishes", es.project.Name, es.env.Name)
		}
		if err := stillNamed(ctx, q, es); err != nil {
			return err
		}
		if m, err := q.GetOpenEnvironmentMove(ctx, es.env.ID); err == nil {
			return moving(m, es, "rename it")
		} else if !store.IsNotFound(err) {
			return err
		}
		n, err := q.CountEnvironmentInFlight(ctx, es.env.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict("%s is deploying; rename it once that finishes", es)
		}
		if _, err := definedEnvironment(ctx, q, es.project.OrgID, req.Name); err != nil {
			return err
		}
		e, err := q.RenameEnvironment(ctx, store.RenameEnvironmentParams{Name: req.Name, ID: es.env.ID})
		if err != nil {
			return err
		}
		if ended, err = q.EndEnvironmentAccessRequests(ctx, store.EndEnvironmentAccessRequestsParams{Now: new(now()), Comment: renamedComment, EnvironmentID: e.ID}); err != nil {
			return err
		}
		rows, err := q.RenameEnvironmentAlerts(ctx, store.RenameEnvironmentAlertsParams{Name: req.Name, OldName: es.env.Name, ProjectID: &es.project.ID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ResolvedAt == nil {
				renamed = append(renamed, r)
			}
		}
		es.env = e
		return nil
	})
	if err == nil {
		c.alerting.Put(renamed...)
		c.bus.renameEnvironment(es.env.ID, es.env.Name)
	}
	unlock()
	if store.IsUnique(err) {
		return apitypes.Environment{}, conflict("environment %q already exists in project %s", req.Name, es.project.Name)
	}
	if err != nil {
		return apitypes.Environment{}, err
	}
	c.audit(ctx, a, "environment.rename", &es.project, &es.env, es.String(), fmt.Sprintf("renamed environment %s to %s", ref.Environment, es.env.Name))
	c.endedRequests(ctx, ended)
	for _, row := range renamed {
		c.publishAlert(row)
	}
	return c.GetEnvironment(ctx, a, EnvRef{es.project.Name, es.env.Name})
}

func stillNamed(ctx context.Context, q *store.Queries, es envScope) error {
	e, err := q.GetEnvironment(ctx, es.env.ID)
	if store.IsNotFound(err) || (err == nil && e.Name != es.env.Name) {
		return conflict("environment %s was renamed or deleted; refresh it and try again", es)
	}
	return err
}

// RenameProject changes only a project's name/address. IDs, running services,
// domains and release snapshots stay unchanged, including during a deployment.
// Archived projects can be renamed too, which frees their name (ADR 0078).
func (c *Core) RenameProject(ctx context.Context, a Actor, name string, req apitypes.RenameProjectRequest) (apitypes.Project, error) {
	p, err := c.projectFor(ctx, a, name, apitypes.ScopeAdmin, "renaming a project")
	if err != nil {
		return apitypes.Project{}, err
	}
	if err := validProjectName(req.Name); err != nil {
		return apitypes.Project{}, err
	}
	c.renameMu.Lock()
	defer c.renameMu.Unlock()

	unlock := c.alerting.Exclusive()
	var renamed []store.Alert
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if p, err = q.GetProject(ctx, p.ID); err != nil {
			return err
		}
		if p.Name != name || (req.ID != 0 && req.ID != p.ID) {
			return conflict("project changed; refresh it before renaming")
		}
		if p.Name == req.Name {
			return nil
		}
		if err := notShared(p, "rename"); err != nil {
			return err
		}
		if p, err = q.RenameProject(ctx, store.RenameProjectParams{Name: req.Name, ID: p.ID}); err != nil {
			return err
		}
		renamed, err = q.RenameProjectAlerts(ctx, store.RenameProjectAlertsParams{Name: req.Name, OldName: &name, ProjectID: &p.ID})
		return err
	})
	if err == nil {
		c.alerting.Put(renamed...)
		if name != p.Name {

			c.bus.renameProject(p.ID, p.Name)
		}
	}
	unlock()
	if store.IsUnique(err) {
		return apitypes.Project{}, projectNameTaken(ctx, c.store.Queries, a, req.Name)
	}
	if err != nil || name == p.Name {
		return toProject(p), err
	}
	out := toProject(p)
	c.bus.publish(busEvent{orgID: p.OrgID, projectID: p.ID, ev: apitypes.Event{
		Type: apitypes.EventProjectRenamed, Project: p.Name,
		ProjectRenamed: &apitypes.ProjectRenamed{PreviousName: name, Project: out},
	}})
	c.audit(ctx, a, "project.rename", &p, nil, p.Name, fmt.Sprintf("renamed project %s to %s", name, p.Name))
	for _, row := range renamed {
		c.publishAlert(row)
	}
	return out, nil
}
