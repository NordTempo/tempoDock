package core

import (
	"cmp"
	"context"
	"slices"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/shareddb"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// ExportProject returns a project's configuration as a manifest (ADR
// 0022): the environments the actor can see, their live services and
// settings, variables, volumes, domains, git connections and jobs (not
// those from a dock.toml, which the release brings). Staged
// changes (services staged for creation too), archived services,
// releases, placement and preview environments are left out. Values are
// exported only when they are made of references and nothing else (ADR
// 0049): they wire services together
// and hold no secret. Every other variable is exported by name.
// Everything is sorted by name so the export diffs well. A fixed number of
// queries, however big the project. Needs read.
func (c *Core) ExportProject(ctx context.Context, a Actor, project string) (apitypes.ProjectExport, error) {
	out := apitypes.ProjectExport{Version: apitypes.ExportVersion, Project: project, Environments: []apitypes.EnvironmentExport{}}
	p, err := c.projectFor(ctx, a, project, apitypes.ScopeRead, "exporting a project")
	if err != nil {
		return out, err
	}
	envs, err := c.store.ListEnvironments(ctx, p.ID)
	if err != nil {
		return out, err
	}
	svcs, err := c.store.ListProjectServices(ctx, p.ID)
	if err != nil {
		return out, err
	}
	vars, err := c.store.ListProjectLiveVariables(ctx, p.ID)
	if err != nil {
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
	gits, err := c.store.ListProjectGitConnections(ctx, p.ID)
	if err != nil {
		return out, err
	}
	logins, err := c.store.ListProjectLogins(ctx, p.ID)
	if err != nil {
		return out, err
	}
	databases, err := c.store.ListProjectConnections(ctx, p.ID)
	if err != nil {
		return out, err
	}
	jobs, err := c.store.ListProjectAPIJobs(ctx, p.ID)
	if err != nil {
		return out, err
	}
	// Preview environments come and go with pull requests (ADR 0056): a
	// project file that named them would make them ordinary ones.
	previews, err := c.previewEnvironments(ctx, p.ID)
	if err != nil {
		return out, err
	}

	bySvc := map[int64]*apitypes.ServiceExport{}
	byEnv := map[int64][]*apitypes.ServiceExport{}
	for _, s := range svcs {
		if s.ArchivedAt != nil || s.Staged == "create" {
			continue
		}
		se := serviceExport(s)
		bySvc[s.ID] = se
		byEnv[s.EnvironmentID] = append(byEnv[s.EnvironmentID], se)
	}
	shared := map[int64][]string{}
	sharedValues := map[int64]map[string]string{}
	for _, v := range vars {
		var se *apitypes.ServiceExport
		if v.ServiceID != nil {
			if se = bySvc[*v.ServiceID]; se == nil {
				continue
			}
		}
		value, err := c.openValue(v.Value, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
		if err != nil {
			return out, err
		}
		ref := value != nil && onlyReferences(*value)
		switch {
		case se == nil && ref:
			if sharedValues[v.EnvironmentID] == nil {
				sharedValues[v.EnvironmentID] = map[string]string{}
			}
			sharedValues[v.EnvironmentID][v.Key] = *value
		case se == nil:
			shared[v.EnvironmentID] = append(shared[v.EnvironmentID], v.Key)
		case ref:
			if se.Values == nil {
				se.Values = map[string]string{}
			}
			se.Values[v.Key] = *value
		default:
			se.Variables = append(se.Variables, v.Key)
		}
	}
	for _, v := range vols {
		if se := bySvc[v.ServiceID]; se != nil && !v.Pending {
			se.Volumes = append(se.Volumes, apitypes.VolumeExport{Name: v.Name, MountPath: v.MountPath})
		}
	}
	for _, d := range domains {
		if se := bySvc[d.ServiceID]; se != nil {
			se.Domains = append(se.Domains, apitypes.DomainExport{Hostname: d.Hostname, RedirectTo: d.RedirectTo, Generated: d.Generated})
		}
	}
	for _, r := range paths {
		if se := bySvc[r.ServiceID]; se != nil && bySvc[r.DomainServiceID] != nil {
			se.Domains = append(se.Domains, apitypes.DomainExport{Hostname: r.Hostname, Path: r.Path, StripPrefix: r.StripPrefix})
		}
	}
	for _, id := range logins {
		if se := bySvc[id]; se != nil {
			se.Access = apitypes.AccessLogin
		}
	}
	for _, g := range gits {
		if se := bySvc[g.ServiceID]; se != nil {
			repo, provider, host := gitAddress(g.Provider, g.HostUrl, g.Repo)
			se.Git = &apitypes.GitExport{Repository: repo, Provider: provider, Host: host, Branch: g.Branch, Directory: g.Dir, Statuses: g.PostStatus}
			if g.Watch != "" {
				se.Git.Watch = watchList(g.Watch)
			}
		}
	}

	for _, j := range jobs {
		if se := bySvc[j.ServiceID]; se != nil {
			je := apitypes.JobExport{Name: j.Name, Schedule: j.Schedule, Timezone: j.Timezone, Command: j.Command, TimeoutSeconds: int(j.TimeoutSeconds), Overlap: apitypes.JobOverlap(j.Overlap)}
			if n := int(j.Concurrency); n != defaultConcurrency(je.Overlap) {
				je.Concurrency = n
			}
			if !j.Enabled {
				je.Enabled = new(false)
			}
			se.Jobs = append(se.Jobs, je)
		}
	}

	for _, e := range envs {
		if !a.canSee(p.OrgID, p.ID, e.ID) || previews[e.ID] != nil {
			continue
		}
		ee := apitypes.EnvironmentExport{Name: e.Name, Kind: apitypes.EnvironmentKind(e.Kind), SharedVariables: shared[e.ID], SharedValues: sharedValues[e.ID]}
		drains, err := c.store.ListLogDrains(ctx, e.ID)
		if err != nil {
			return out, err
		}
		for _, d := range drains {
			ee.LogDrains = append(ee.LogDrains, apitypes.LogDrainExport{Name: d.Name, Kind: apitypes.LogDrainKind(d.Kind), Target: d.Target})
		}
		for _, d := range databases {
			if d.DatabaseConnection.EnvironmentID == e.ID {
				ee.SharedDatabases = append(ee.SharedDatabases, sharedDatabaseExport(d.DatabaseConnection, d.ServerProject, d.Data))
			}
		}
		sorted.By(ee.SharedDatabases, func(x, y apitypes.SharedDatabaseExport) int { return cmp.Compare(x.Name, y.Name) })
		for _, se := range byEnv[e.ID] {

			slices.Sort(se.Variables)
			sorted.By(se.Volumes, func(x, y apitypes.VolumeExport) int { return cmp.Compare(x.Name, y.Name) })
			sorted.By(se.Domains, func(x, y apitypes.DomainExport) int { return cmp.Compare(x.Hostname+x.Path, y.Hostname+y.Path) })
			ee.Services = append(ee.Services, *se)
		}
		slices.Sort(ee.SharedVariables)
		sorted.By(ee.Services, func(x, y apitypes.ServiceExport) int { return cmp.Compare(x.Name, y.Name) })
		out.Environments = append(out.Environments, ee)
	}
	sorted.By(out.Environments, func(x, y apitypes.EnvironmentExport) int { return cmp.Compare(x.Name, y.Name) })

	creds, err := c.store.ListRegistryCredentials(ctx, p.OrgID)
	if err != nil {
		return out, err
	}
	for _, cr := range creds {
		if slices.ContainsFunc(out.Environments, func(e apitypes.EnvironmentExport) bool {
			return slices.ContainsFunc(e.Services, func(s apitypes.ServiceExport) bool { return s.Image != "" && imageRegistry(s.Image) == cr.Host })
		}) {
			out.RegistryCredentials = append(out.RegistryCredentials, cr.Host)
		}
	}
	return out, nil
}

func sharedDatabaseExport(c store.DatabaseConnection, database, data string) apitypes.SharedDatabaseExport {
	out := apitypes.SharedDatabaseExport{Name: c.Name}
	if database != c.Name {
		out.Database = database
	}
	if c.Access != string(apitypes.DatabaseOwner) {
		out.Data, out.Access = data, apitypes.DatabaseAccess(c.Access)
	}
	if c.ConnectionLimit != shareddb.DefaultLimit {
		out.ConnectionLimit = int(c.ConnectionLimit)
	}
	return out
}

func serviceExport(s store.Service) *apitypes.ServiceExport {
	out := &apitypes.ServiceExport{
		Name: s.Name, Template: apitypes.Template(s.Template), Stopped: s.StoppedAt != nil, Image: s.Image, Port: int(s.Port),
		HealthCheckPath: s.HealthCheckPath, HealthCheckTimeoutSeconds: int(s.HealthCheckTimeoutSeconds),
		StartCommand: s.StartCommand, DockerfilePath: s.DockerfilePath, BuildCommand: s.BuildCommand,
		MemoryMB: int(s.MemoryMb), CPUs: s.Cpus,
		HealthCheckIntervalSeconds:     int(s.HealthCheckIntervalSeconds),
		HealthCheckProbeTimeoutSeconds: int(s.HealthCheckProbeTimeoutSeconds),
		HealthCheckRetries:             int(s.HealthCheckRetries),
		HealthCheckStartPeriodSeconds:  int(s.HealthCheckStartPeriodSeconds),
		Database:                       apitypes.DatabaseSetting(s.Database), DatabaseURLVariable: s.DatabaseUrlVariable,
		PreDeployCommand: s.PreDeployCommand, PreDeployTimeoutSeconds: int(s.PreDeployTimeoutSeconds),
		PreDeploySnapshot: s.PreDeploySnapshot,
	}
	if !s.SecurityHeaders {

		out.SecurityHeaders = new(false)
	}
	return out
}
