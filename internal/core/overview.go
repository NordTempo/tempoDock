package core

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/backuprun"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/publicdomain"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Overview returns a project's environments and services with status,
// releases, domains and staged-change counts in one call, for project pages.
// It reads the whole project in a few queries (services, release heads,
// volumes, domains, latest backups, uptime, plus staged changes per
// environment), however many services it has.
func (c *Core) Overview(ctx context.Context, a Actor, project string) (apitypes.ProjectOverview, error) {
	p, err := c.projectFor(ctx, a, project, apitypes.ScopeRead, "reading a project")
	if err != nil {
		return apitypes.ProjectOverview{}, err
	}
	out := apitypes.ProjectOverview{Project: toProject(p), Environments: []apitypes.EnvironmentOverview{}}
	envs, err := c.store.ListEnvironments(ctx, p.ID)
	if err != nil {
		return out, err
	}
	servers, err := c.serverRows(ctx)
	if err != nil {
		return out, err
	}
	prs, err := c.previewEnvironments(ctx, p.ID)
	if err != nil {
		return out, err
	}
	svcs, err := c.store.ListProjectServices(ctx, p.ID)
	if err != nil {
		return out, err
	}
	diags, err := c.store.ListProjectDiagnosisHeads(ctx, p.ID)
	if err != nil {
		return out, err
	}
	diagOf := make(map[int64]*apitypes.DiagnosisRef, len(diags))
	for _, d := range diags {
		diagOf[d.ReleaseID] = &apitypes.DiagnosisRef{ID: d.ID, Kind: apitypes.DiagnosisKind(d.Kind), Rule: d.Rule, Summary: d.Summary}
	}
	heads, err := c.store.ListProjectReleaseHeads(ctx, p.ID)
	if err != nil {
		return out, err
	}
	serviceIDs := make([]int64, len(svcs))
	for i, s := range svcs {
		serviceIDs[i] = s.ID
	}
	rollbackTo, err := c.rollbackTargets(ctx, serviceIDs...)
	if err != nil {
		return out, err
	}
	// The live images' scans (ADR 0074), for the overview's strip.
	scanRows, err := c.store.ListProjectImageScans(ctx, p.ID)
	if err != nil {
		return out, err
	}
	scanOf := make(map[int64]store.ImageScan, len(scanRows))
	for _, r := range scanRows {
		scanOf[r.ServiceID] = store.ImageScan{
			ID: r.ID, ImageKey: r.ImageKey, LocalRef: r.LocalRef, State: r.State, Distro: r.Distro, Packages: r.Packages,
			MatchedAt: r.MatchedAt, DbBuiltAt: r.DbBuiltAt, Critical: r.Critical, High: r.High, Medium: r.Medium,
			Low: r.Low, Other: r.Other, Fixable: r.Fixable, Kev: r.Kev, Truncated: r.Truncated, WorstFix: r.WorstFix, Error: r.Error,
			BaseImage: r.BaseImage, BaseDigest: r.BaseDigest, BaseMoved: r.BaseMoved, BaseCheckedAt: r.BaseCheckedAt, BaseLatest: r.BaseLatest,
		}
	}
	if err := c.netServiceScans(ctx, p, scanOf); err != nil {
		return out, err
	}
	vols, err := c.store.ListProjectVolumes(ctx, p.ID)
	if err != nil {
		return out, err
	}
	domains, err := c.store.ListProjectDomains(ctx, p.ID)
	if err != nil {
		return out, err
	}
	paths, err := c.store.ListProjectDomainPaths(ctx, p.ID)
	if err != nil {
		return out, err
	}
	backups, err := c.latestBackups(ctx, p.ID)
	if err != nil {
		return out, err
	}
	uptimes, err := c.uptime.ServiceUptimes(ctx, p.ID)
	if err != nil {
		return out, err
	}

	places, err := c.store.ListProjectPlaces(ctx, p.ID)
	if err != nil {
		return out, err
	}

	svcsByEnv := map[int64][]store.Service{}
	for i, start := 1, 0; i <= len(svcs); i++ {
		if i == len(svcs) || svcs[i].EnvironmentID != svcs[start].EnvironmentID {
			svcsByEnv[svcs[start].EnvironmentID] = svcs[start:i:i]
			start = i
		}
	}
	previous := map[int64][]string{}
	for _, pl := range places {
		if pl.EnvironmentID == nil {
			continue
		}
		taken := slices.ContainsFunc(svcsByEnv[*pl.EnvironmentID], func(s store.Service) bool { return s.Name == pl.Name })
		if !taken && !slices.Contains(previous[pl.ServiceID], pl.Name) {
			previous[pl.ServiceID] = append(previous[pl.ServiceID], pl.Name)
		}
	}
	releases := releaseHeadsByService(heads, len(svcs))
	stateful := make(map[int64]bool, len(vols))
	for _, v := range vols {
		stateful[v.ServiceID] = stateful[v.ServiceID] || !v.Pending
	}
	domainsBySvc := make(map[int64][]store.Domain, len(domains))
	for _, d := range domains {
		domainsBySvc[d.ServiceID] = append(domainsBySvc[d.ServiceID], d)
	}

	// Running moves, for every environment at once (ADR 0053), and those of
	// services that ended in the last hour.
	moves, err := c.store.ListCurrentMoves(ctx, new(now().Add(-time.Hour)))
	if err != nil {
		return out, err
	}
	movingTo, moveOf := map[int64]int64{}, map[int64]store.EnvironmentMove{}
	for _, m := range moves {
		if m.ToEnvironmentID == nil {
			movingTo[m.EnvironmentID] = m.ToServerID
			continue
		}
		moveOf[m.EnvironmentID], moveOf[*m.ToEnvironmentID] = m, m
	}

	conns, err := c.store.ListProjectConnections(ctx, p.ID)
	if err != nil {
		return out, err
	}
	connected := map[int64][]apitypes.ConnectedDatabase{}
	for _, conn := range conns {
		d := conn.DatabaseConnection
		connected[d.EnvironmentID] = append(connected[d.EnvironmentID], apitypes.ConnectedDatabase{
			Name: d.Name, Database: conn.ServerProject, Environment: conn.ServerEnvironment, Data: conn.Data,
			Access: apitypes.DatabaseAccess(d.Access), CreatedAt: d.CreatedAt,
		})
	}

	for _, e := range envs {
		if !a.canSee(p.OrgID, p.ID, e.ID) {
			continue
		}
		es := envScope{p, e}
		srv := servers[e.ServerID]
		ing := c.ingressOf(srv)
		link := c.linkOfServer(a, srv)
		pending, _, vars, err := c.stagedChanges(ctx, c.store.Queries, es, false)
		if err != nil {
			return out, err
		}
		uses := c.addressUses(svcsByEnv[e.ID], vars, domains, releases)
		env := c.toEnvironment(a, p, e, srv)
		env.Preview = prs[e.ID]
		if to, ok := movingTo[e.ID]; ok {
			env.Moving, env.MovingTo = true, a.serverName(servers[to].Name)
		}
		eo := apitypes.EnvironmentOverview{
			Environment: env, PendingChanges: pending.Count,
			Services:  make([]apitypes.ServiceOverview, 0, len(svcsByEnv[e.ID])),
			Databases: append([]apitypes.ConnectedDatabase{}, connected[e.ID]...),
		}
		if m, ok := moveOf[e.ID]; ok {
			sm, err := c.toServiceMove(ctx, a, m)
			if err != nil {
				return out, err
			}
			eo.ServiceMove = &sm
		}
		for _, s := range svcsByEnv[e.ID] {
			ss := svcScope{es, s}
			rh := releases[s.ID]
			var active *int64
			so := apitypes.ServiceOverview{PreviousNames: previous[s.ID], Domains: make([]apitypes.Domain, 0, len(domainsBySvc[s.ID]))}
			// Each with its service's newest diagnosis, when it is that
			// release's (ADR 0071).
			withDiag := func(r *store.Release) *apitypes.ReleaseSummary {
				out := summarize(*r)
				out.Diagnosis = diagOf[r.ID]
				return out
			}
			if rh.active != nil {
				active = &rh.active.Number
				so.ActiveRelease = withDiag(rh.active)
			}
			if rh.deploying != nil {
				so.Deploying = summarize(*rh.deploying)
			}
			if rh.latest != nil {
				so.LatestRelease = withDiag(rh.latest)
			}
			if rh.lastFailed != nil {
				so.LastFailedDeploy = withDiag(rh.lastFailed)
			}
			so.RollbackTo = rollbackTo[s.ID]
			so.Service = c.serviceOf(ss, link, pending, active, stateful[s.ID])
			if sc, ok := scanOf[s.ID]; ok && rh.active != nil {
				scan := vulns.ToImageScan(sc, c.imageName(rh.active.ImageRef, apitypes.ImageUse{Project: p.Name, Service: s.Name, Release: rh.active.Number}))
				so.Scan = &scan
			}
			if b, ok := backups[s.ID]; ok {
				run := backuprun.ToRun(b, s.Name, nil)
				so.Backup = &run
			}
			for _, d := range domainsBySvc[s.ID] {
				dom := c.toDomain(ss, d, domainsBySvc[s.ID], ing)
				dom.Paths = pathsOn(a, paths, s.ID, d.Hostname, ing)
				so.Domains = append(so.Domains, dom)
			}
			so.Paths = pathsFrom(a, paths, s.ID, ing)
			so.Uptime = uptimes[s.ID]
			so.AddressUses = uses[s.ID]
			eo.Services = append(eo.Services, so)
		}
		out.Environments = append(out.Environments, eo)
	}
	return out, nil
}

// addressUses lists, by service ID, the variables of an environment's
// services that get a service's address (publicdomain.Uses). Databases
// from a template are left out: they use none. A value or release that
// doesn't open is passed over, as this is only a hint.
func (c *Core) addressUses(svcs []store.Service, vars []store.Variable, domains []store.Domain, releases map[int64]releaseHeads) map[int64][]apitypes.AddressUse {
	if !slices.ContainsFunc(vars, c.namesAddress) {
		return nil
	}
	shared, own := map[string]string{}, map[int64]map[string]string{}
	for _, v := range vars {
		value, err := c.openValue(v.Value, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
		if err != nil || value == nil {
			continue
		}
		if v.ServiceID == nil {
			shared[v.Key] = *value
			continue
		}
		if own[*v.ServiceID] == nil {
			own[*v.ServiceID] = map[string]string{}
		}
		own[*v.ServiceID][v.Key] = *value
	}
	public := publicdomain.Pick(domains)
	services := map[string]publicdomain.Service{}
	for _, s := range svcs {
		if _, database := dbtemplates.Of(s); database || s.ArchivedAt != nil {
			continue
		}
		rh := releases[s.ID]
		ps := publicdomain.Service{Address: public[s.ID], Variables: maps.Clone(shared)}
		maps.Copy(ps.Variables, own[s.ID])
		if rh.active != nil && rh.deploying == nil && s.StoppedAt == nil {
			ps.Running = func() map[string]string {
				cfg, err := c.openConfig(*rh.active)
				if err != nil {
					return nil
				}
				return cfg.Env
			}
		}
		services[s.Name] = ps
	}
	uses := publicdomain.Uses(services, shared)
	out := map[int64][]apitypes.AddressUse{}
	for _, s := range svcs {
		if s.ArchivedAt == nil {
			out[s.ID] = uses[s.Name]
		}
	}
	return out
}

type addressVar struct {
	sealed string
	names  bool
}

const maxAddressVars = 10_000

func (c *Core) namesAddress(v store.Variable) bool {
	c.addressVarsMu.Lock()
	seen, ok := c.addressVars[v.ID]
	c.addressVarsMu.Unlock()
	if ok && seen.sealed == string(v.Value) {
		return seen.names
	}
	value, err := c.openValue(v.Value, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
	seen = addressVar{string(v.Value), err == nil && value != nil && strings.Contains(*value, "."+publicdomain.Key)}
	c.addressVarsMu.Lock()
	if len(c.addressVars) >= maxAddressVars {
		clear(c.addressVars)
	}
	c.addressVars[v.ID] = seen
	c.addressVarsMu.Unlock()
	return seen.names
}

func (c *Core) rollbackTargets(ctx context.Context, serviceIDs ...int64) (map[int64]int64, error) {
	rows, err := c.store.ListRollbackTargets(ctx, serviceIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int64, len(rows))
	for _, r := range rows {
		out[r.ServiceID] = r.Number
	}
	return out, nil
}

type releaseHeads struct {
	active, deploying, latest, lastFailed *store.Release
}

func releaseHeadsByService(rows []store.Release, services int) map[int64]releaseHeads {
	out := make(map[int64]releaseHeads, services)
	for i := range rows {
		r := &rows[i]
		h := out[r.ServiceID]
		switch status := apitypes.ReleaseStatus(r.Status); {
		case status == apitypes.ReleaseActive:
			h.active = r
		case !status.Done():
			h.deploying = r
		case status == apitypes.ReleaseFailed && r.ErrorCode != string(apitypes.CodeDeployCanceled) &&
			r.Source != string(apitypes.SourceRollback) && r.Source != string(apitypes.SourceRestart):
			// Only the query's last-deploy row is a failed deploy that
			// isn't the latest release; a failed latest one is both. A
			// canceled one is neither (ADR 0086).
			h.lastFailed = r
		}
		if h.latest == nil || r.Number > h.latest.Number {
			h.latest = r
		}
		out[r.ServiceID] = h
	}
	return out
}

// AuditFilter narrows the audit log. Action matches as a prefix
// ("release." matches every release action). Before pages backwards by ID.
// Service needs Project and Environment.
type AuditFilter struct {
	Project, Environment, Service, Action string
	Before                                int64
	Limit                                 int
	// Platform lists the platform's events (those in no org) instead of
	// the actor's org's; operators only.
	Platform bool
}

// ListAudit returns the actor's org's audit events, newest first, or with
// f.Platform the platform's. Actors limited to a project or environment
// only see events there.
func (c *Core) ListAudit(ctx context.Context, a Actor, f AuditFilter) ([]apitypes.AuditEvent, error) {
	if f.Platform {
		if err := a.requirePlatform(PlatformView, "reading the platform's audit log"); err != nil {
			return nil, err
		}
		if f.Project != "" || f.Service != "" {
			return nil, invalid("the platform's audit log has no projects; drop the project filter")
		}
	} else if err := a.require(apitypes.ScopeRead, "reading the audit log"); err != nil {
		return nil, err
	}
	if f.Service != "" {
		return c.listServiceAudit(ctx, a, f)
	}
	params := store.ListAuditEventsParams{MaxRows: int64(f.Limit), BeforeID: f.Before}
	if !f.Platform {
		params.OrgID = &a.OrgID
	}
	if params.MaxRows <= 0 || params.MaxRows > auditPageMax {
		params.MaxRows = 100
	}
	if params.BeforeID <= 0 {
		params.BeforeID = math.MaxInt64
	}
	var projectID *int64
	switch {
	case f.Environment != "":
		es, err := c.envFor(ctx, a, EnvRef{f.Project, f.Environment}, apitypes.ScopeRead, "reading the audit log")
		if err != nil {
			return nil, err
		}
		projectID, params.EnvironmentID = &es.project.ID, &es.env.ID
	case f.Project != "":
		p, err := c.projectFor(ctx, a, f.Project, apitypes.ScopeRead, "reading the audit log")
		if err != nil {
			return nil, err
		}
		projectID = &p.ID
	}
	if a.ProjectID != 0 {
		projectID = &a.ProjectID
	}
	if a.EnvironmentID != 0 {
		params.EnvironmentID = &a.EnvironmentID
	}
	if f.Action != "" {
		params.ActionFrom, params.ActionTo = prefixRange(f.Action)
	}
	want := int(params.MaxRows)
	if a.hasGrants {
		params.MaxRows = auditPageMax
	}
	out := make([]apitypes.AuditEvent, 0, want)
	for range auditPages {
		rows, err := c.auditRows(ctx, params, projectID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			e := r.AuditEvent
			if a.hasGrants && !a.canSee(a.OrgID, deref(e.ProjectID), deref(e.EnvironmentID)) {
				continue // a person whose grants don't reach it (ADR 0080)
			}
			out = append(out, apitypes.AuditEvent{
				ID: e.ID, Actor: e.Actor, ActorKind: e.ActorKind, Action: e.Action,
				Project: r.ProjectName, Environment: r.EnvironmentName,
				Target: e.Target, Summary: e.Summary, DetailID: e.DetailID, CreatedAt: e.CreatedAt,
			})
			if len(out) == want {
				return out, nil
			}
		}
		if len(rows) < int(params.MaxRows) {
			break
		}
		params.BeforeID = rows[len(rows)-1].AuditEvent.ID
	}
	return out, nil
}

// auditPages is how many pages of auditPageMax events are read to find the
// ones a person's grants reach.
const auditPages, auditPageMax = 40, 500

func (c *Core) auditRows(ctx context.Context, params store.ListAuditEventsParams, projectID *int64) ([]store.ListAuditEventsRow, error) {
	var rows []store.ListAuditEventsRow
	switch {
	case projectID == nil && params.EnvironmentID == nil && params.ActionFrom != nil:

		arows, err := c.store.ListAuditEventsByAction(ctx, store.ListAuditEventsByActionParams{
			OrgID: params.OrgID, ActionFrom: *params.ActionFrom, ActionTo: *params.ActionTo, BeforeID: params.BeforeID, MaxRows: params.MaxRows,
		})
		if err != nil {
			return nil, err
		}
		rows = make([]store.ListAuditEventsRow, len(arows))
		for i, r := range arows {
			rows[i] = store.ListAuditEventsRow(r)
		}
	case projectID != nil && params.ActionFrom != nil:
		prows, err := c.store.ListProjectAuditEventsByAction(ctx, store.ListProjectAuditEventsByActionParams{
			ProjectID: projectID, ActionFrom: *params.ActionFrom, ActionTo: *params.ActionTo,
			BeforeID: params.BeforeID, EnvironmentID: params.EnvironmentID, MaxRows: params.MaxRows,
		})
		if err != nil {
			return nil, err
		}
		rows = make([]store.ListAuditEventsRow, len(prows))
		for i, r := range prows {
			rows[i] = store.ListAuditEventsRow(r)
		}
	case projectID != nil:

		prows, err := c.store.ListProjectAuditEvents(ctx, store.ListProjectAuditEventsParams{
			ProjectID: projectID, BeforeID: params.BeforeID, EnvironmentID: params.EnvironmentID,
			ActionFrom: params.ActionFrom, ActionTo: params.ActionTo, MaxRows: params.MaxRows,
		})
		if err != nil {
			return nil, err
		}
		rows = make([]store.ListAuditEventsRow, len(prows))
		for i, r := range prows {
			rows[i] = store.ListAuditEventsRow(r)
		}
	default:
		var err error
		if rows, err = c.store.ListAuditEvents(ctx, params); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// ListDatabases returns every database of the org the actor can see, by
// project, environment and name, each with its latest backup and the
// services that use it. Previews' databases are left out. Scope: read.
func (c *Core) ListDatabases(ctx context.Context, a Actor) ([]apitypes.OrgDatabase, error) {
	if err := a.require(apitypes.ScopeRead, "listing databases"); err != nil {
		return nil, err
	}
	rows, err := c.store.ListOrgServices(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(r store.ListOrgServicesRow) bool {
		return a.checkEnv(apitypes.ScopeRead, "listing databases", r.Project, r.Environment) != nil
	})
	out := []apitypes.OrgDatabase{}
	var ids, linkEnvs []int64
	siblings := map[int64][]store.Service{}
	for _, r := range rows {
		es := envScope{r.Project, r.Environment}
		siblings[es.env.ID] = append(siblings[es.env.ID], r.Service)
		if engine, _ := detectDatabase(r.Service); engine == "" {
			continue
		}
		ids = append(ids, r.Service.ID)
		if n := len(linkEnvs); (n == 0 || linkEnvs[n-1] != es.env.ID) &&
			a.checkEnv(apitypes.ScopeRead, "listing variables", es.project, es.env) == nil {
			linkEnvs = append(linkEnvs, es.env.ID)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	servers, err := c.serverRows(ctx)
	if err != nil {
		return nil, err
	}
	backupRows, err := c.store.ListServicesLatestBackups(ctx, ids)
	if err != nil {
		return nil, err
	}
	backups := make(map[int64]store.Backup, len(backupRows))
	for _, b := range backupRows {
		backups[b.ServiceID] = b
	}
	usedBy, err := c.databaseUsers(ctx, linkEnvs, siblings, nil)
	if err != nil {
		return nil, err
	}
	connected, err := c.store.ListConnectedProjects(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	projects := map[int64][]string{}
	for _, r := range connected {
		if name := r.Project.Name; a.canSee(a.OrgID, r.Project.ID, r.Environment.ID) && !slices.Contains(projects[r.ServiceID], name) {
			projects[r.ServiceID] = append(projects[r.ServiceID], name)
		}
	}
	for _, r := range rows {
		srv := servers[r.Environment.ServerID]
		s := c.serviceOf(svcScope{envScope{r.Project, r.Environment}, r.Service}, c.linkOfServer(a, srv), apitypes.PendingChanges{}, r.ActiveRelease, true)
		if s.DataEngine == "" {
			continue
		}
		db := apitypes.OrgDatabase{
			Project: s.Project, Environment: s.Environment, EnvironmentKind: apitypes.EnvironmentKind(r.Environment.Kind),
			Service: s.Name, Engine: s.DataEngine, Template: s.Template, Server: a.serverName(srv.Name),
			Status: s.Status, ActiveRelease: s.ActiveRelease, StoppedAt: s.StoppedAt, Usage: s.Usage,
			Shared: r.Project.Kind == string(apitypes.ProjectDatabase), EffectiveLimits: s.EffectiveLimits, UsedBy: usedBy[r.Environment.ID][s.Name],
			Projects: projects[r.Service.ID],
		}
		if db.UsedBy == nil {
			db.UsedBy = []string{}
		}
		if b, ok := backups[r.Service.ID]; ok {
			run := backuprun.ToRun(b, s.Name, nil)
			db.Backup = &run
		}
		out = append(out, db)
	}
	return out, nil
}

// databaseUsers says, for each of envs, which services point at each
// service, and at each of their connections to shared databases. A shared
// variable counts for every service that gets it.
func (c *Core) databaseUsers(ctx context.Context, envs []int64, services map[int64][]store.Service, connections map[int64][]string) (map[int64]map[string][]string, error) {
	domainRows, err := c.store.ListEnvironmentsDomains(ctx, envs)
	if err != nil {
		return nil, err
	}
	variableRows, err := c.store.ListEnvironmentsVariables(ctx, envs)
	if err != nil {
		return nil, err
	}
	envOf := map[int64]int64{}
	for _, env := range envs {
		for _, s := range services[env] {
			envOf[s.ID] = env
		}
	}
	domains, variables := map[int64][]store.Domain{}, map[int64][]store.Variable{}
	for _, d := range domainRows {
		domains[envOf[d.ServiceID]] = append(domains[envOf[d.ServiceID]], d)
	}
	type own struct {
		service int64
		key     string
	}
	sets := map[own]bool{}
	for _, v := range variableRows {
		variables[v.EnvironmentID] = append(variables[v.EnvironmentID], v)
		if v.ServiceID != nil && v.Value != nil {
			sets[own{*v.ServiceID, v.Key}] = true
		}
	}
	out := make(map[int64]map[string][]string, len(envs))
	for _, env := range envs {
		found, err := c.findLinks(services[env], domains[env], nil, variables[env], connections[env]...)
		if err != nil {
			return nil, err
		}
		out[env] = map[string][]string{}
		use := func(to, from string) {
			if to != from && !slices.Contains(out[env][to], from) {
				out[env][to] = append(out[env][to], from)
			}
		}
		for _, l := range found {
			if l.From != "" {
				use(l.To, l.From)
				continue
			}
			for _, s := range services[env] {
				if s.ArchivedAt == nil && slices.ContainsFunc(l.Variables, func(key string) bool { return !sets[own{s.ID, key}] }) {
					use(l.To, s.Name)
				}
			}
		}
		for _, users := range out[env] {
			slices.Sort(users)
		}
	}
	return out, nil
}

// toServiceMove is a move as a sees it: without the names of a project it
// has no access to, and of the services there.
func (c *Core) toServiceMove(ctx context.Context, a Actor, m store.EnvironmentMove) (apitypes.ServiceMove, error) {
	from, err := c.envByID(ctx, m.EnvironmentID)
	if err != nil {
		return apitypes.ServiceMove{}, err
	}
	to, err := c.envByID(ctx, *m.ToEnvironmentID)
	if err != nil {
		return apitypes.ServiceMove{}, err
	}
	rows, err := c.store.ListEnvironmentMoveServices(ctx, m.ID)
	if err != nil {
		return apitypes.ServiceMove{}, err
	}
	out := apitypes.ServiceMove{
		ID: m.ID, Project: from.project.Name, Environment: from.env.Name, ToProject: to.project.Name, ToEnvironment: to.env.Name,
		Status: apitypes.MoveStatus(m.Status), Step: apitypes.MoveStep(m.Step), Services: []apitypes.MovedService{},
		HeldFrom: m.DowntimeFrom, HeldTo: m.DowntimeTo, CreatedBy: m.CreatedBy, StartedAt: m.StartedAt, FinishedAt: m.FinishedAt,
	}
	seesFrom, seesTo := a.canSee(from.project.OrgID, from.project.ID, from.env.ID), a.canSee(to.project.OrgID, to.project.ID, to.env.ID)
	told := func(text string) string {
		if text != "" && (!seesFrom || !seesTo) {
			return "only those with access to both projects can see why"
		}
		return text
	}
	for _, r := range rows {
		how := apitypes.MovesWaiting
		switch {
		case r.NewReleaseID == nil:
			how = apitypes.MovesIdle
		case r.Beside:
			how = apitypes.MovesBeside
		case r.Stateful:
			how = apitypes.MovesStopped
		}
		s := apitypes.MovedService{Service: r.Name, Name: r.NewName, How: how, Status: r.Status, Error: told(r.Error)}
		if !seesFrom {
			s.Service = ""
		}
		if !seesTo {
			s.Name = ""
		}
		out.Services = append(out.Services, s)
	}
	out.Error = told(m.Error)
	if !seesFrom {
		out.Project, out.Environment = "", ""
	}
	if !seesTo {
		out.ToProject, out.ToEnvironment = "", ""
	}
	sorted.By(out.Services, func(a, b apitypes.MovedService) int {
		return cmp.Or(strings.Compare(a.Service, b.Service), strings.Compare(a.Name, b.Name))
	})
	return out, nil
}
