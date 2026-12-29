package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/images"
	"github.com/NordTempo/tempoDock/internal/core/links"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/core/shareddb"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/store"
)

func settingsOf(s store.Service) apitypes.ServiceSettings {
	return apitypes.ServiceSettings{
		Image: s.Image, Port: int(s.Port), HealthCheckPath: s.HealthCheckPath,
		HealthCheckTimeoutSeconds: int(s.HealthCheckTimeoutSeconds), StartCommand: s.StartCommand,
		DockerfilePath: s.DockerfilePath, BuildCommand: s.BuildCommand, MemoryMB: int(s.MemoryMb), CPUs: s.Cpus,
		HealthCheckIntervalSeconds:     int(s.HealthCheckIntervalSeconds),
		HealthCheckProbeTimeoutSeconds: int(s.HealthCheckProbeTimeoutSeconds),
		HealthCheckRetries:             int(s.HealthCheckRetries),
		HealthCheckStartPeriodSeconds:  int(s.HealthCheckStartPeriodSeconds),
		PreDeployCommand:               s.PreDeployCommand, PreDeployTimeoutSeconds: int(s.PreDeployTimeoutSeconds),
		PreDeploySnapshot: s.PreDeploySnapshot, SecurityHeaders: s.SecurityHeaders,
	}
}

func pendingSettings(s store.Service) (*apitypes.ServiceSettings, error) {
	if s.PendingSettings == nil {
		return nil, nil
	}
	var p apitypes.ServiceSettings
	if err := json.Unmarshal([]byte(*s.PendingSettings), &p); err != nil {
		return nil, fmt.Errorf("service %d pending settings: %w", s.ID, err)
	}
	return &p, nil
}

func validateSettings(s apitypes.ServiceSettings, registry string, pulls *egress.Guard) error {
	if err := images.ValidateRef(s.Image, registry, pulls); err != nil {
		return err
	}
	switch {
	case s.Port < 0 || s.Port > 65535:
		return invalid("port must be between 0 and 65535")
	case s.HealthCheckPath != "" && !strings.HasPrefix(s.HealthCheckPath, "/"):
		return invalid("health check path must start with /")
	case s.HealthCheckTimeoutSeconds < 0 || s.MemoryMB < 0 || s.CPUs < 0 || s.PreDeployTimeoutSeconds < 0:
		return invalid("timeouts and limits can't be negative")
	case s.HealthCheckIntervalSeconds < -1 || s.HealthCheckIntervalSeconds > relconfig.MaxLivenessSeconds:
		return invalid("health check interval must be between 0 and %d seconds (0 means %d), or -1 to turn the ongoing check off", relconfig.MaxLivenessSeconds, relconfig.DefaultLivenessInterval)
	case s.HealthCheckProbeTimeoutSeconds < 0 || s.HealthCheckProbeTimeoutSeconds > relconfig.MaxProbeTimeoutSeconds:
		return invalid("health check probe timeout must be between 0 and %d seconds (0 means %d)", relconfig.MaxProbeTimeoutSeconds, relconfig.DefaultProbeTimeout)
	case s.HealthCheckRetries < 0 || s.HealthCheckRetries > relconfig.MaxLivenessRetries:
		return invalid("health check retries must be between 0 and %d (0 means %d)", relconfig.MaxLivenessRetries, relconfig.DefaultLivenessRetries)
	case s.HealthCheckStartPeriodSeconds < 0 || s.HealthCheckStartPeriodSeconds > relconfig.MaxLivenessSeconds:
		return invalid("health check start period must be between 0 and %d seconds (0 means the health check timeout)", relconfig.MaxLivenessSeconds)
	case s.PreDeployTimeoutSeconds > int(maxPreDeployTimeout/time.Second):
		return invalid("pre-deploy timeout can be at most %d seconds (%s)", int(maxPreDeployTimeout/time.Second), maxPreDeployTimeout)
	case s.PreDeployCommand != "" && strings.TrimSpace(s.PreDeployCommand) == "":
		return invalid("pre-deploy command is blank; set it to an empty string to remove it")
	}
	if strings.HasPrefix(strings.TrimSpace(s.StartCommand), "[") {
		if _, ok := execForm(s.StartCommand); !ok {
			return invalid(`a start command starting with [ is in exec form: a JSON array of strings, like ["worker", "--queue", "mail"]`)
		}
	}
	return nil
}

// execForm reads a start command in exec form, a JSON array of strings
// like a Dockerfile's CMD ["worker"]: its arguments replace the image's
// command as they are, without a shell, for images whose entrypoint takes
// its mode as arguments (ADR 0083). Any other start command runs with
// `sh -c`.
func execForm(cmd string) ([]string, bool) {
	cmd = strings.TrimSpace(cmd)
	if !strings.HasPrefix(cmd, "[") {
		return nil, false
	}
	var args []string
	if err := json.Unmarshal([]byte(cmd), &args); err != nil || len(args) == 0 {
		return nil, false
	}
	return args, true
}

// ListServices returns an environment's services, including archived ones.
func (c *Core) ListServices(ctx context.Context, a Actor, ref EnvRef) ([]apitypes.Service, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeRead, "listing services")
	if err != nil {
		return nil, err
	}

	pending, rows, _, err := c.stagedChanges(ctx, c.store.Queries, es, false)
	if err != nil {
		return nil, err
	}
	actives, err := c.store.ListEnvironmentActiveReleases(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	active := make(map[int64]*int64, len(actives))
	for _, r := range actives {
		active[r.ServiceID] = &r.Number
	}
	vols, err := c.store.ListEnvironmentVolumes(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	stateful := map[int64]bool{}
	for _, v := range vols {
		stateful[v.ServiceID] = stateful[v.ServiceID] || !v.Pending
	}
	link := c.linkOf(ctx, a, es.env.ServerID)
	out := make([]apitypes.Service, 0, len(rows))
	for _, s := range rows {
		out = append(out, c.serviceOf(svcScope{es, s}, link, pending, active[s.ID], stateful[s.ID]))
	}
	return out, nil
}

// GetService returns one service.
func (c *Core) GetService(ctx context.Context, a Actor, ref ServiceRef) (apitypes.Service, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading a service")
	if err != nil {
		return apitypes.Service{}, err
	}
	pending, _, _, err := c.stagedChanges(ctx, c.store.Queries, ss.envScope, false)
	if err != nil {
		return apitypes.Service{}, err
	}
	return c.toService(ctx, a, ss, pending)
}

// CreateService creates a service. Its settings are live immediately (there
// is nothing running yet); nothing is deployed.
func (c *Core) CreateService(ctx context.Context, a Actor, ref EnvRef, req apitypes.CreateServiceRequest) (apitypes.Service, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeDeploy, "creating a service")
	if err != nil {
		return apitypes.Service{}, err
	}
	if err := notArchived(es.project); err != nil {
		return apitypes.Service{}, err
	}
	if err := validServiceName(req.Name); err != nil {
		return apitypes.Service{}, err
	}
	if err := notShared(es.project, "add a service to"); err != nil {
		return apitypes.Service{}, err
	}

	var git *appRepoTarget
	var gitReq apitypes.GitConnectRequest
	if req.Git != nil {
		if req.Template != apitypes.TemplateNone || req.Image != "" {
			return apitypes.Service{}, invalid("a service from a repository is built from it; drop the image and the template")
		}
		branch := strings.TrimSpace(req.Git.Branch)
		repo, _, dir, err := validGitTarget(req.Git.Repo, cmp.Or(branch, "main"), req.Git.Dir)
		if err != nil {
			return apitypes.Service{}, err
		}
		if branch != "" {
			if _, branch, _, err = validGitTarget(repo, branch, dir); err != nil {
				return apitypes.Service{}, err
			}
		}
		if git, err = c.resolveAppTarget(ctx, es.project.OrgID, repo, branch, dir); err != nil {
			return apitypes.Service{}, err
		}
		gitReq = apitypes.GitConnectRequest{Mode: apitypes.GitModeApp, Repo: git.repo.FullName, Branch: git.branch, Dir: dir}
	}
	if req.Template != apitypes.TemplateNone {
		t, ok := dbtemplates.All[req.Template]
		if !ok {
			return apitypes.Service{}, invalid("unknown template %q; the templates are %s", req.Template, dbtemplates.Names())
		}
		ss, err := c.createFromTemplate(ctx, a, es, req.Name, t, templateOptions{})
		if ss.svc.ID == 0 {
			return apitypes.Service{}, err
		}
		svc, terr := c.toService(ctx, a, ss, apitypes.PendingChanges{})
		if err != nil {
			return svc, err
		}
		return svc, terr
	}
	set := apitypes.ServiceSettings{
		Image: req.Image, Port: req.Port, HealthCheckPath: req.HealthCheckPath,
		HealthCheckTimeoutSeconds: req.HealthCheckTimeoutSeconds, StartCommand: req.StartCommand,
		DockerfilePath: req.DockerfilePath, BuildCommand: req.BuildCommand, MemoryMB: req.MemoryMB, CPUs: req.CPUs,
		HealthCheckIntervalSeconds:     req.HealthCheckIntervalSeconds,
		HealthCheckProbeTimeoutSeconds: req.HealthCheckProbeTimeoutSeconds,
		HealthCheckRetries:             req.HealthCheckRetries,
		HealthCheckStartPeriodSeconds:  req.HealthCheckStartPeriodSeconds,
		PreDeployCommand:               req.PreDeployCommand, PreDeployTimeoutSeconds: req.PreDeployTimeoutSeconds,
		PreDeploySnapshot: req.PreDeploySnapshot,
		// On unless the request turns them off (ADR 0107).
		SecurityHeaders: req.SecurityHeaders == nil || *req.SecurityHeaders,
	}
	if err := validateSettings(set, c.images.Registry(), &c.pulls); err != nil {
		return apitypes.Service{}, err
	}
	s, err := c.createService(ctx, c.store.Queries, store.CreateServiceParams{
		EnvironmentID: es.env.ID, Name: req.Name, Image: set.Image, Port: int64(set.Port),
		HealthCheckPath: set.HealthCheckPath, HealthCheckTimeoutSeconds: int64(set.HealthCheckTimeoutSeconds),
		StartCommand: set.StartCommand, DockerfilePath: set.DockerfilePath, BuildCommand: set.BuildCommand,
		MemoryMb: int64(set.MemoryMB), Cpus: set.CPUs,
		HealthCheckIntervalSeconds:     int64(set.HealthCheckIntervalSeconds),
		HealthCheckProbeTimeoutSeconds: int64(set.HealthCheckProbeTimeoutSeconds),
		HealthCheckRetries:             int64(set.HealthCheckRetries),
		HealthCheckStartPeriodSeconds:  int64(set.HealthCheckStartPeriodSeconds),
		PreDeployCommand:               set.PreDeployCommand, PreDeployTimeoutSeconds: int64(set.PreDeployTimeoutSeconds),
		PreDeploySnapshot: set.PreDeploySnapshot, SecurityHeaders: set.SecurityHeaders,
	})
	if store.IsUnique(err) {
		return apitypes.Service{}, conflict("service %q already exists in %s", req.Name, es)
	}
	if err != nil {
		return apitypes.Service{}, err
	}
	c.audit(ctx, a, "service.create", &es.project, &es.env, es.String()+"/"+s.Name, "created service")
	if git != nil {
		ss := svcScope{es, s}
		where := fmt.Sprintf("-s %s -e %s -p %s", s.Name, es.env.Name, es.project.Name)
		if _, err := c.connectGit(ctx, a, ss, gitReq, git); err != nil {
			return apitypes.Service{}, fmt.Errorf("created service %s, but connecting it to %s failed (connect it with `dock git connect %s %s`): %w", ss, gitReq.Repo, gitReq.Repo, where, err)
		}
		if _, err := c.GitDeploy(ctx, a, ServiceRef{Project: ref.Project, Environment: ref.Environment, Service: s.Name}, apitypes.GitDeployRequest{}); err != nil {
			return apitypes.Service{}, fmt.Errorf("created service %s from %s, but its first deploy didn't start (start it with `dock git deploy %s`): %w", ss, gitReq.Repo, where, err)
		}
	}
	return c.toService(ctx, a, svcScope{es, s}, apitypes.PendingChanges{})
}

// UpdateService stages settings changes, optionally applying the
// environment's staged changes right away.
func (c *Core) UpdateService(ctx context.Context, a Actor, ref ServiceRef, req apitypes.UpdateServiceRequest) (apitypes.ChangeResult, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "changing service settings")
	if err != nil {
		return apitypes.ChangeResult{}, err
	}
	if ss.svc.ArchivedAt != nil {
		return apitypes.ChangeResult{}, invalid("service %s is archived", ss)
	}
	live := settingsOf(ss.svc)
	next := live
	if p, err := pendingSettings(ss.svc); err != nil {
		return apitypes.ChangeResult{}, err
	} else if p != nil {
		next = *p
	}
	patch(&next.Image, req.Image)
	patch(&next.Port, req.Port)
	patch(&next.HealthCheckPath, req.HealthCheckPath)
	patch(&next.HealthCheckTimeoutSeconds, req.HealthCheckTimeoutSeconds)
	patch(&next.StartCommand, req.StartCommand)
	patch(&next.DockerfilePath, req.DockerfilePath)
	patch(&next.BuildCommand, req.BuildCommand)
	patch(&next.MemoryMB, req.MemoryMB)
	patch(&next.CPUs, req.CPUs)
	patch(&next.HealthCheckIntervalSeconds, req.HealthCheckIntervalSeconds)
	patch(&next.HealthCheckProbeTimeoutSeconds, req.HealthCheckProbeTimeoutSeconds)
	patch(&next.HealthCheckRetries, req.HealthCheckRetries)
	patch(&next.HealthCheckStartPeriodSeconds, req.HealthCheckStartPeriodSeconds)
	patch(&next.PreDeployCommand, req.PreDeployCommand)
	patch(&next.PreDeployTimeoutSeconds, req.PreDeployTimeoutSeconds)
	patch(&next.PreDeploySnapshot, req.PreDeploySnapshot)
	patch(&next.SecurityHeaders, req.SecurityHeaders)
	if err := validateSettings(next, c.images.Registry(), &c.pulls); err != nil {
		return apitypes.ChangeResult{}, err
	}
	var staged *string
	if next != live {
		b, _ := json.Marshal(next)
		s := string(b)
		staged = &s
	}
	if err := c.store.SetPendingSettings(ctx, store.SetPendingSettingsParams{PendingSettings: staged, ID: ss.svc.ID}); err != nil {
		return apitypes.ChangeResult{}, err
	}
	c.audit(ctx, a, "service.update", &ss.project, &ss.env, ss.String(), "staged settings: "+describeSettings(live, next))
	return c.changeResult(ctx, a, ss.envScope, req.Apply)
}

func patch[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

// ArchiveService archives a service: its routes are removed and its
// container is stopped in the background. Volumes and the database rows
// are kept; real deletion is a separate, later operation. Refused while
// its environment switches to another server.
func (c *Core) ArchiveService(ctx context.Context, a Actor, ref ServiceRef) (apitypes.Service, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "archiving a service")
	if err != nil {
		return apitypes.Service{}, err
	}
	if last, err := c.lastDatabase(ctx, ss); err != nil {
		return apitypes.Service{}, err
	} else if last {
		return c.archiveSharedDatabase(ctx, a, ss)
	}
	var done []archivedService

	err = c.store.Tx(ctx, func(q *store.Queries) error {
		as, ok, err := archiveTx(ctx, q, ss)
		if ok {
			done = append(done, as)
		}
		ss = as.svcScope
		return err
	})
	if err != nil {
		return apitypes.Service{}, err
	}
	var notes []string
	if len(done) > 0 {
		notes, _ = c.finishArchive(ctx, done)
		c.regUpkeep.MaybePrune()
		c.audit(ctx, a, "service.archive", &ss.project, &ss.env, ss.String(), archiveSummary("archived service; volumes kept", notes))
	}
	svc, err := c.toService(ctx, a, ss, apitypes.PendingChanges{})
	svc.ArchiveNotes = notes
	return svc, err
}

func archiveSummary(summary string, notes []string) string {
	return strings.Join(append([]string{summary}, notes...), "; ")
}

type archivedService struct {
	svcScope
	active       *store.Release
	siteArchived bool
}

func archiveTx(ctx context.Context, q *store.Queries, ss svcScope) (archivedService, bool, error) {
	svc, err := q.GetService(ctx, ss.svc.ID)
	if err := cmp.Or(err, stillIn(ss, svc)); err != nil {
		return archivedService{svcScope: ss}, false, err
	}
	ss.svc = svc
	as := archivedService{svcScope: ss}
	if svc.ArchivedAt != nil {
		return as, false, nil
	}
	// Where it runs may have changed since the caller looked.
	if as.env, err = q.GetEnvironment(ctx, ss.env.ID); err != nil {
		return as, false, err
	}
	if err := notSwitching(ctx, q, as.envScope, "archive "+ss.svc.Name); err != nil {
		return as, false, err
	}
	if users, err := shareddb.Users(ctx, q, ss.public()); err != nil {
		return as, false, err
	} else if len(users) > 0 {
		return as, false, conflict("%s is used by %s; disconnect them first (`dock db disconnect %s -p <project>`)", ss.svc.Name, strings.Join(users, ", "), ss.svc.Name)
	}
	if inflight, err := q.GetInFlightRelease(ctx, ss.svc.ID); err == nil {
		return as, false, errf(apitypes.CodeDeployInProgress, "release %d of %s is deploying; wait for it to finish before archiving", inflight.Number, ss)
	} else if !store.IsNotFound(err) {
		return as, false, err
	}
	n := now()
	as.svc.ArchivedAt = &n
	if err := q.ArchiveService(ctx, store.ArchiveServiceParams{ArchivedAt: &n, ID: ss.svc.ID}); err != nil {
		return as, false, err
	}

	if err := q.SetServiceRecordsAbsent(ctx, store.SetServiceRecordsAbsentParams{UpdatedAt: n, ServiceID: ss.svc.ID}); err != nil {
		return as, false, err
	}
	if err := q.SetServiceDNSRecordsAbsent(ctx, store.SetServiceDNSRecordsAbsentParams{UpdatedAt: n, ServiceID: ss.svc.ID}); err != nil {
		return as, false, err
	}
	// Its site stops counting and keeps its history (ADR 0104).
	sites, err := q.ArchiveServiceSite(ctx, store.ArchiveServiceSiteParams{ArchivedAt: &n, ServiceID: &ss.svc.ID})
	if err != nil {
		return as, false, err
	}
	as.siteArchived = sites > 0
	active, err := q.GetActiveRelease(ctx, ss.svc.ID)
	switch {
	case store.IsNotFound(err):
		return as, true, nil
	case err != nil:
		return as, false, err
	}
	if err := q.SupersedeRelease(ctx, active.ID); err != nil {
		return as, false, err
	}
	active.Status = string(apitypes.ReleaseSuperseded)
	as.active = &active
	return as, true, nil
}

func (c *Core) finishArchive(ctx context.Context, done []archivedService) (notes []string, stopped *sync.WaitGroup) {
	stopped = &sync.WaitGroup{}
	c.kickCloudflare()
	c.dnsConns.Kick()
	c.uptime.Kick()
	links := map[int64]serverLink{}
	stopping := map[int64]int{}
	if slices.ContainsFunc(done, func(as archivedService) bool { return as.siteArchived }) {
		c.analyticsSitesChanged(ctx)
	}
	for _, as := range done {
		c.pitr.Archived(ctx, as.public())
		id := as.env.ServerID
		if _, ok := links[id]; !ok {
			links[id] = c.linkOf(ctx, System, id)
		}
		if as.active != nil {
			stopping[id]++
		}
	}
	for _, id := range slices.Sorted(maps.Keys(links)) {
		switch link := links[id]; {
		case link.status == apitypes.ServerOnline:
			if err := c.applyRoutes(ctx, id); err != nil {
				c.log.Error("apply routes after archive", "server", id, "err", err)
			}
		case stopping[id] == 0:
		case link.status == apitypes.ServerRevoked:
			notes = append(notes, fmt.Sprintf("containers on a revoked server were left running (%d); a platform operator can remove them on that machine, or join it again and they are removed", stopping[id]))
		default:
			notes = append(notes, fmt.Sprintf("the server is %s: its containers (%d) are stopped when it reconnects", link.status, stopping[id]))
		}
	}
	for _, as := range done {
		c.setStatus(as.svcScope, apitypes.ServiceStatus{State: apitypes.ServiceNone})

		var hostnames []string
		if ds, err := c.store.ListDomainsByService(ctx, as.svc.ID); err != nil {
			c.log.Error("list domains after archive", "service", as.svc.ID, "err", err)
		} else {
			for _, d := range ds {
				hostnames = append(hostnames, d.Hostname)
			}
		}
		c.resolveServiceAlerts(ctx, as.svc.ID, hostnames)
		if as.active == nil {
			continue
		}
		c.publishRelease(ctx, as.svcScope, *as.active)
		if link := links[as.env.ServerID]; link.status != apitypes.ServerOnline {
			msg := fmt.Sprintf("Release %d stops when its server reconnects: %s was archived", as.active.Number, as.svc.Name)
			if link.status == apitypes.ServerRevoked {
				msg = fmt.Sprintf("Release %d was left running on a revoked server: %s was archived; a platform operator can remove its container there", as.active.Number, as.svc.Name)
			}
			c.releaseEvent(ctx, as.svcScope, *as.active, msg)
			continue
		}
		c.wg.Add(1)
		stopped.Add(1)
		c.goCaught("stopping an archived service", func() {
			defer c.wg.Done()
			defer stopped.Done()
			ctx, ss, rel := c.ctx, as.svcScope, *as.active
			c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Stopping release %d: %s was archived", rel.Number, ss.svc.Name))
			if err := c.retire(ctx, ss, rel.ID); err != nil {
				if ctx.Err() == nil {
					c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Could not stop release %d (it keeps its port until it is removed): %v", rel.Number, err))
				}
				return
			}
			c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Stopped release %d; volumes are kept", rel.Number))
		})
	}
	// Their images go once their containers have (ADR 0035 amendment 2).
	var online []int64
	for id, link := range links {
		if link.status == apitypes.ServerOnline {
			online = append(online, id)
		}
	}
	c.images.PruneArchived(online, stopped)
	c.endOldPasswords(ctx)
	return notes, stopped
}

// ListVolumes returns a service's volumes, including staged ones.
func (c *Core) ListVolumes(ctx context.Context, a Actor, ref ServiceRef) ([]apitypes.Volume, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing volumes")
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListVolumes(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Volume, 0, len(rows))
	for _, v := range rows {
		out = append(out, apitypes.Volume{
			Name: v.Name, Service: ss.svc.Name, MountPath: v.MountPath, DockerName: v.DockerName,
			Pending: v.Pending, CreatedAt: v.CreatedAt,
		})
	}
	return out, nil
}

// AddVolume stages a new volume for a service.
func (c *Core) AddVolume(ctx context.Context, a Actor, ref ServiceRef, req apitypes.AddVolumeRequest) (apitypes.ChangeResult, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "adding a volume")
	if err != nil {
		return apitypes.ChangeResult{}, err
	}
	if err := validName("volume", req.Name); err != nil {
		return apitypes.ChangeResult{}, err
	}
	if !path.IsAbs(req.MountPath) || path.Clean(req.MountPath) == "/" {
		return apitypes.ChangeResult{}, invalid("mount path must be an absolute path other than /")
	}
	_, err = c.store.CreateVolume(ctx, store.CreateVolumeParams{
		ServiceID: ss.svc.ID, Name: req.Name, MountPath: path.Clean(req.MountPath), Pending: true,
		DockerName: ss.public().DockerName(req.Name),
	})
	if store.IsUnique(err) {
		return apitypes.ChangeResult{}, conflict("service %s already has a volume named %s or mounted at %s", ss, req.Name, req.MountPath)
	}
	if err != nil {
		return apitypes.ChangeResult{}, err
	}
	c.audit(ctx, a, "volume.add", &ss.project, &ss.env, ss.String(), fmt.Sprintf("staged volume %s at %s", req.Name, req.MountPath))
	return c.changeResult(ctx, a, ss.envScope, req.Apply)
}

func (c *Core) toService(ctx context.Context, a Actor, ss svcScope, pending apitypes.PendingChanges) (apitypes.Service, error) {
	var active *int64
	if r, err := c.store.GetActiveRelease(ctx, ss.svc.ID); err == nil {
		active = &r.Number
	} else if !store.IsNotFound(err) {
		return apitypes.Service{}, err
	}
	vols, err := c.store.ListVolumes(ctx, ss.svc.ID)
	if err != nil {
		return apitypes.Service{}, err
	}
	stateful := slices.ContainsFunc(vols, func(v store.Volume) bool { return !v.Pending })
	return c.serviceOf(ss, c.linkOf(ctx, a, ss.env.ServerID), pending, active, stateful), nil
}

func (c *Core) serviceOf(ss svcScope, link serverLink, pending apitypes.PendingChanges, active *int64, stateful bool) apitypes.Service {
	s := apitypes.Service{
		ID: ss.svc.ID, Project: ss.project.Name, Environment: ss.env.Name, Name: ss.svc.Name,
		ServiceSettings: settingsOf(ss.svc), Status: link.mark(c.getStatus(ss.svc.ID)),
		ActiveRelease: active, Stateful: stateful,
		Database: apitypes.DatabaseSetting(ss.svc.Database), DatabaseURLVariable: ss.svc.DatabaseUrlVariable,
		AutoUpdate: ss.svc.AutoUpdate != 0,
		CreatedAt:  ss.svc.CreatedAt, ArchivedAt: ss.svc.ArchivedAt, Staged: ss.svc.Staged,
		PendingChanges:  pending.CountFor(ss.svc.Name),
		EffectiveLimits: c.limitsOf(ss.svc.MemoryMb, ss.svc.Cpus),
	}
	s.DataEngine, _ = detectDatabase(ss.svc)
	s.Template = apitypes.Template(ss.svc.Template)
	if ss.svc.FromTemplate != "" {
		s.FromTemplate = &apitypes.FromTemplate{Name: ss.svc.FromTemplate, Revision: int(ss.svc.FromTemplateRevision)}
	}
	if ss.svc.StoppedAt != nil {

		s.StoppedAt, s.StoppedBy = ss.svc.StoppedAt, ss.svc.StoppedBy
		s.Status.State = apitypes.ServiceStopped
		return s
	}
	if ss.env.AsleepAt != nil && active != nil {

		if st := s.Status.State; st != apitypes.ServiceRunning || !c.isWaking(ss.env.ID) {
			s.Status.State = apitypes.ServiceAsleep
		}
		return s
	}
	if active != nil {
		if u, ok := c.stats.serviceUsage(ss.svc.ID); ok {
			s.Usage = &u
		}
	}
	return s
}

func (c *Core) limitsOf(memoryMB int64, cpus float64) apitypes.EffectiveLimits {
	l := apitypes.EffectiveLimits{EffectiveMemoryMB: int(memoryMB), EffectiveCPUs: cpus}
	if l.EffectiveMemoryMB == 0 {
		l.EffectiveMemoryMB, l.MemoryFromDefault = c.cfg.Defaults.MemoryMB, true
	}
	if l.EffectiveCPUs == 0 {
		l.EffectiveCPUs, l.CPUsFromDefault = c.cfg.Defaults.CPUs, true
	}
	return l
}

// RenameService changes a service's name in its environment: its address on
// the environment's network, its page and what references and commands call
// it. Its ID, volumes, domains, history and settings stay.
//
// A running service first gets a release that answers to both names, so
// nothing is renamed when that fails, and a service with a volume stops for
// as long as a deploy of it takes. Then the name, the references to it and
// its open alerts change at once, and the services whose variables changed
// get config releases. Addresses typed by hand are listed, not changed: the
// service answers to its old name while a running service uses it
// (stillCalled). With DryRun nothing changes.
//
// It takes an admin, and refuses a preview's services and a service that is
// deploying, being restored or moving. Access requests waiting for the
// environment end: their calls may name the service as it was.
func (c *Core) RenameService(ctx context.Context, a Actor, ref ServiceRef, req apitypes.RenameServiceRequest) (apitypes.RenameServiceResult, error) {
	out := apitypes.RenameServiceResult{From: ref.Service, To: req.Name, Redeploys: []string{}, ByHand: []string{}, AlsoIn: []string{}, Releases: []apitypes.ServiceRelease{}}
	a.dryRun = req.DryRun
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeAdmin, "renaming a service")
	if err != nil {
		return out, err
	}
	switch err := validServiceName(req.Name); {
	case err != nil:
		return out, err
	case req.ID != 0 && req.ID != ss.svc.ID:
		return out, conflict("service %s is another service now; refresh it before renaming", ss)
	case req.Name == ss.svc.Name && !req.DryRun:
		return out, invalid("service %s is already called that; give it a new name", ss)
	case ss.env.Preview:
		return out, invalid("%s is a preview environment, whose services are named after those it copies; rename the service there", ss.envScope)
	case ss.svc.Staged == "create":
		return out, invalid("service %s is staged, not created yet; apply the environment's changes (`dock apply`) first", ss)
	}
	if err := errors.Join(notArchived(ss.project), notShared(ss.project, "rename a service of")); err != nil {
		return out, err
	}

	to := req.Name
	if to == ss.svc.Name {
		to = "dry-run-" + randomHex(8)
	}
	plan, err := c.planRename(ctx, ss, to)
	if err != nil {
		return out, err
	}
	out.Stops, out.ByHand = plan.stops, plan.byHand
	for _, s := range plan.changed {
		out.Redeploys = append(out.Redeploys, s.Name)
	}
	if out.AlsoIn, err = c.namesakes(ctx, a, ss); err != nil {
		return out, err
	}
	if src, err := c.store.GetComposeSource(ctx, ss.env.ID); err == nil {
		out.ComposeFile = src.Repo + "/" + src.Path
	} else if !store.IsNotFound(err) {
		return out, err
	}
	if req.DryRun {
		return out, nil
	}

	if _, going := c.renaming.LoadOrStore(ss.env.ID, struct{}{}); going {
		return out, busy("a service of %s is being renamed; try again once that finishes", ss.envScope)
	}
	defer c.renaming.Delete(ss.env.ID)
	// A closed browser tab doesn't end it halfway.
	ctx = context.WithoutCancel(ctx)
	if plan.config != nil || len(plan.changed) > 0 {
		if err := c.canDeploy(ss.env); err != nil {
			return out, err
		}
		if ss.envScope, err = c.awake(ctx, ss.envScope, a.Name); err != nil {
			return out, err
		}
		// Waking takes a while, in which its settings can change.
		if plan, err = c.planRename(ctx, ss, req.Name); err != nil {
			return out, err
		}
	}
	var both store.Release
	if plan.config != nil {
		if both, err = c.answerToBoth(ctx, a, ss, req.Name, plan.config); err != nil {
			return out, err
		}
		out.Releases = append(out.Releases, apitypes.ServiceRelease{Service: req.Name, Number: both.Number})
	}

	from := ss.String()
	rels, err := c.renameNow(ctx, a, &ss, req.Name, both)
	for tries := 0; CodeOf(err) == apitypes.CodeDeployInProgress && tries < 5; tries++ {
		if err := c.awaitDeploys(ctx, ss.env.ID); err != nil {
			return out, err
		}
		rels, err = c.renameNow(ctx, a, &ss, req.Name, both)
	}
	if err != nil {
		c.answerToOne(ctx, a, ss, both)
		return out, err
	}
	c.audit(ctx, a, "service.rename", &ss.project, &ss.env, ss.String(), fmt.Sprintf("renamed service %s to %s", from, ss.svc.Name))
	for _, r := range rels {
		c.launch(ctx, a, r.ss, r.rel, r.spec)
		c.releaseEvent(ctx, r.ss, r.rel, fmt.Sprintf("Deploying with the new address of %s, which was called %s", ss.svc.Name, ref.Service))
		out.Releases = append(out.Releases, apitypes.ServiceRelease{Service: r.ss.svc.Name, Number: r.rel.Number})
	}
	status := c.getStatus(ss.svc.ID)
	c.publish(ss, apitypes.Event{Type: apitypes.EventServiceStatus, ServiceStatus: &status})
	return out, nil
}

func dataBusy(ss svcScope) error {
	return conflict("a backup, snapshot or restore of %s is running, or the backups are moving; rename it once that finishes", ss)
}

// planRename is what renaming ss does. It changes nothing.
func (c *Core) planRename(ctx context.Context, ss svcScope, to string) (serviceRename, error) {
	var plan serviceRename
	if c.claims.Busy(ss.svc.ID) {
		return plan, dataBusy(ss)
	}
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		var err error
		if plan, err = c.renameTx(ctx, q, ss, to); err != nil {
			return err
		}
		return errDryRun
	})
	if !errors.Is(err, errDryRun) {
		return plan, err
	}
	return plan, nil
}

// awaitDeploys waits until the deploys that run in an environment end.
func (c *Core) awaitDeploys(ctx context.Context, envID int64) error {
	svcs, err := c.store.ListServices(ctx, envID)
	if err != nil {
		return err
	}
	for _, s := range svcs {
		r, err := c.store.GetInFlightRelease(ctx, s.ID)
		if store.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if run := c.deploys.get(r.ID); run != nil {
			<-run.done
		}
	}
	return nil
}

func validServiceName(name string) error {
	if name == sharedScope || name == orgScope {
		return invalid("%q is reserved for variable references (${{%s.KEY}})", name, name)
	}
	return validName("service", name)
}

// answerToBoth deploys ss with config, which answers to its name and to the
// one it gets, and waits until that runs.
func (c *Core) answerToBoth(ctx context.Context, a Actor, ss svcScope, to string, config *relconfig.Config) (store.Release, error) {
	rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceConfig, config: config})
	if err != nil {
		return rel, err
	}
	c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Answering to %s and %s, before %s is renamed", ss.svc.Name, to, ss.svc.Name))
	if run := c.deploys.get(rel.ID); run != nil {
		<-run.done
	}
	if rel, err = c.store.GetRelease(ctx, rel.ID); err != nil {
		return rel, err
	}
	if rel.Status != string(apitypes.ReleaseActive) {
		return rel, conflict("%s keeps its name: release %d, which answers to both names, didn't start: %s", ss, rel.Number, cmp.Or(rel.Error, rel.Status))
	}
	return rel, nil
}

// answerToOne deploys ss, which keeps its name after all, as it was before
// both, the release that answers to two. It does nothing when both isn't
// what runs, or a preview is reading its data: that works with both too.
func (c *Core) answerToOne(ctx context.Context, a Actor, ss svcScope, both store.Release) {
	active, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if both.ID == 0 || err == nil && active.ID != both.ID {
		return
	}
	copying, cerr := c.store.ListCopyingPreviewData(ctx)
	if slices.ContainsFunc(copying, func(d store.ListCopyingPreviewDataRow) bool { return d.FromServiceID == ss.svc.ID }) {
		return
	}
	if err = cmp.Or(err, cerr); err == nil {
		_, err = c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceConfig})
	}
	if err != nil {
		c.log.Warn("deploy a service that wasn't renamed", "service", ss.String(), "err", err)
	}
}

// renameNow renames ss for good and queues the releases of the services that
// changes. both is the release that answers to both names, zero when ss
// needs none: when another went live meanwhile, nothing is renamed. ss has
// the new name after it.
func (c *Core) renameNow(ctx context.Context, a Actor, ss *svcScope, to string, both store.Release) ([]queuedRelease, error) {
	c.renameMu.Lock()
	defer c.renameMu.Unlock()
	if !c.claims.Claim(ss.svc.ID) {
		return nil, dataBusy(*ss)
	}
	defer c.claims.Release(ss.svc.ID)
	unlock := c.alerting.Exclusive()
	var rels []queuedRelease
	var renamed []store.Alert
	var ended []store.AccessRequest
	next := *ss
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		rels, renamed = nil, nil
		plan, err := c.renameTx(ctx, q, *ss, to)
		if err != nil {
			return err
		}
		if plan.config != nil {
			return conflict("%s was deployed or changed while it was renamed, and keeps its name; rename it again", ss)
		}
		if err := leavePlace(ctx, q, *ss, both.Number); err != nil {
			return err
		}
		if next.svc, err = q.GetService(ctx, ss.svc.ID); err != nil {
			return err
		}
		live := c.liveVars(q, next.envScope)
		for _, s := range plan.changed {
			spec := releaseSpec{source: apitypes.SourceConfig}
			dss, rel, err := c.createRelease(ctx, q, a, svcScope{ss.envScope, s}, spec, live)
			if err != nil {
				return fmt.Errorf("release %s: %w", dss, err)
			}
			rels = append(rels, queuedRelease{dss, rel, spec})
		}
		rows, err := q.RenameServiceAlerts(ctx, store.RenameServiceAlertsParams{Name: to, OldName: ss.svc.Name, ServiceID: &ss.svc.ID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ResolvedAt == nil {
				renamed = append(renamed, r)
			}
		}
		ended, err = q.EndEnvironmentAccessRequests(ctx, store.EndEnvironmentAccessRequestsParams{
			Now: new(now()), Comment: serviceRenamedComment, EnvironmentID: ss.env.ID,
		})
		return err
	})
	if err == nil {
		c.alerting.Put(renamed...)
	}
	unlock()
	if err != nil {
		return nil, err
	}
	*ss = next
	c.endedRequests(ctx, ended)
	for _, row := range renamed {
		c.publishAlert(row)
	}
	return rels, nil
}

// serviceRename is what a rename does to an environment.
type serviceRename struct {
	// config is the release the service runs with first, which answers to
	// both names; nil while it doesn't run.
	config *relconfig.Config
	stops  bool
	// changed are the running services whose variables have the new name.
	changed []store.Service
	// byHand are the variables, as service.KEY, and commands, as
	// service.start_command, that name the old address themselves.
	byHand []string
}

// renameTx renames ss in q's transaction, with every reference to it. While
// anything in the environment deploys it is refused: a deploy that fails
// puts the variables back that it had.
func (c *Core) renameTx(ctx context.Context, q *store.Queries, ss svcScope, to string) (serviceRename, error) {
	var out serviceRename
	from := ss.svc.Name
	if svc, err := q.GetService(ctx, ss.svc.ID); store.IsNotFound(err) || err == nil && svc.Name != from {
		return out, conflict("service %s was renamed or deleted; refresh it and try again", ss)
	} else if err != nil {
		return out, err
	}
	if err := errors.Join(notMovingIn(ctx, q, ss.envScope, "rename the service"), notMovingData(ctx, q, ss.envScope), c.volumes.RestoreWriting(ss.public(), "rename")); err != nil {
		return out, err
	}
	all, err := q.ListServices(ctx, ss.env.ID)
	if err != nil {
		return out, err
	}
	for _, s := range all {
		if r, err := q.GetInFlightRelease(ctx, s.ID); err == nil {
			return out, deployInProgress(svcScope{ss.envScope, s}, r)
		} else if !store.IsNotFound(err) {
			return out, err
		}
	}
	copying, err := q.ListCopyingPreviewData(ctx)
	if err != nil {
		return out, err
	}
	for _, d := range copying {
		if i := slices.IndexFunc(all, func(s store.Service) bool { return s.ID == d.FromServiceID }); i >= 0 {
			return out, conflict("a preview is being made with the data of %s; rename %s once that is done", all[i].Name, ss)
		}
	}
	conns, err := q.ListEnvironmentConnections(ctx, ss.env.ID)
	if err != nil {
		return out, err
	}
	if err := errors.Join(notAConnection(conns, to), c.notAnswered(ctx, q, ss.env.ID, ss.svc.ID, to)); err != nil {
		return out, err
	}
	live := c.liveVars(q, ss.envScope)
	before, _, err := live.services(ctx)
	if err != nil {
		return out, err
	}

	err = q.RenameService(ctx, store.RenameServiceParams{Name: to, ID: ss.svc.ID})
	if store.IsUnique(err) {
		return out, conflict("service %q already exists in %s; an archived service keeps its name until it is renamed", to, ss.envScope)
	}
	if err != nil {
		return out, err
	}
	if err := c.rewriteVariables(ctx, q, ss.envScope, func(v store.Variable, val string) string {
		if v.ServiceID != nil && *v.ServiceID == ss.svc.ID {
			val = ownAddress(ss.svc, v.Key, val, from, to)
		}
		return links.Repoint(val, from, to)
	}); err != nil {
		return out, err
	}
	for _, s := range all {
		scope, key, _ := strings.Cut(s.DatabaseUrlVariable, ".")
		if scope != from || key == "" {
			continue
		}
		if _, err := q.SetServiceDatabaseSettings(ctx, store.SetServiceDatabaseSettingsParams{Database: s.Database, DatabaseUrlVariable: to + "." + key, ID: s.ID}); err != nil {
			return out, err
		}
	}
	typed, err := c.byName(ctx, q, ss.env.ID, from)
	if err != nil {
		return out, err
	}
	out.byHand = typed[from]

	live.changed()
	after, broken, err := live.services(ctx)
	if err != nil {
		return out, err
	}
	svcs, err := q.ListServices(ctx, ss.env.ID)
	if err != nil {
		return out, err
	}
	for _, s := range svcs {
		if s.ArchivedAt != nil || s.StoppedAt != nil {
			continue
		}
		active, err := q.GetActiveRelease(ctx, s.ID)
		if store.IsNotFound(err) {
			continue
		}
		if err != nil {
			return out, err
		}
		if s.ID != ss.svc.ID {
			if broken[s.ID] == nil && !maps.Equal(before[s.ID], after[s.ID]) {
				if err := c.volumes.RestoreWriting(svcScope{ss.envScope, s}.public(), "deploy"); err != nil {
					return out, err
				}
				out.changed = append(out.changed, s)
			}
			continue
		}
		was, err := c.openConfig(active)
		if err != nil {
			return out, err
		}
		cfg, err := c.resolveConfig(ctx, q, svcScope{ss.envScope, s}, was.Repo, live)
		if err != nil {
			return out, err
		}
		cfg.Published = cfg.Published || was.Published
		earlier := slices.DeleteFunc(cfg.Aliases, func(name string) bool { return name == to || name == from })
		cfg.Aliases = append([]string{to, from}, earlier...)
		if same, err := sameConfig(was, cfg); err != nil {
			return out, err
		} else if !same {
			out.config, out.stops = &cfg, len(cfg.Mounts) > 0
		}
	}
	return out, nil
}

// stillIn refuses a change to ss when svc, the service as it is now, went to
// another project after ss was looked up.
func stillIn(ss svcScope, svc store.Service) error {
	if svc.EnvironmentID != ss.env.ID {
		return conflict("%s moved to another project meanwhile; do it there", ss)
	}
	return nil
}

// inPlace fails when a service went to another project since es was looked up
// as its place. A release of it read before this has the values of es.
func (c *Core) inPlace(ctx context.Context, es envScope, serviceID int64) error {
	svc, err := c.store.GetService(ctx, serviceID)
	if err != nil {
		return err
	}
	if svc.EnvironmentID != es.env.ID {
		return conflict("the service moved to another project meanwhile; look there")
	}
	return nil
}

// sameConfig reports whether a service runs the same with a and with b.
func sameConfig(a, b relconfig.Config) (bool, error) {
	x, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	y, err := json.Marshal(b)
	return bytes.Equal(x, y), err
}

// ownAddress is val, a variable of svc's own, with the address its template
// put there changed from one name to another.
func ownAddress(svc store.Service, key, val, from, to string) string {
	tmpl, ok := dbtemplates.Of(svc)
	if !ok {
		return val
	}
	was := tmpl.Vars(from, "")[key]
	for _, before := range []string{"@", "//"} {
		if strings.Contains(was, before+from+":") {
			return strings.Replace(val, before+from+":", before+to+":", 1)
		}
	}
	return val
}

// leavePlace records that ss has another name from now on. next is its first
// release that was made for that name, 0 for the next one it gets.
func leavePlace(ctx context.Context, q *store.Queries, ss svcScope, next int64) error {
	if next == 0 {
		var err error
		if next, err = q.NextReleaseNumber(ctx, ss.svc.ID); err != nil {
			return err
		}
	}
	places, err := q.ListServicePlaces(ctx, ss.svc.ID)
	if err != nil {
		return err
	}
	since := ss.svc.CreatedAt
	if n := len(places); n > 0 {
		since = places[n-1].LeftAt
	}
	return q.AddServicePlace(ctx, store.AddServicePlaceParams{
		ServiceID: ss.svc.ID, EnvironmentID: &ss.env.ID, Name: ss.svc.Name, NextRelease: next, Since: since, LeftAt: now(),
	})
}

// byName are the live variables of an environment, as service.KEY, and
// commands, as service.start_command, that name each of hosts themselves.
// Commands count as the service has them set and as its release runs them.
func (c *Core) byName(ctx context.Context, q *store.Queries, envID int64, hosts ...string) (map[string][]string, error) {
	svcs, err := q.ListServices(ctx, envID)
	if err != nil {
		return nil, err
	}
	names, out, addresses := map[int64]string{}, map[string][]string{}, map[string]links.Host{}
	for _, host := range hosts {
		out[host], addresses[host] = []string{}, links.NewHost(host)
	}
	for _, s := range svcs {
		if s.ArchivedAt != nil {
			continue
		}
		names[s.ID] = s.Name
		jobs, err := q.ListServiceJobs(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		commands := map[string][]string{"start_command": {s.StartCommand}, "pre_deploy_command": {s.PreDeployCommand}}
		for _, j := range jobs {
			commands["jobs."+j.Name] = []string{j.Command}
		}
		if r, err := q.GetActiveRelease(ctx, s.ID); err == nil {
			cfg, err := c.openConfig(r)
			if err != nil {
				return nil, err
			}
			commands["start_command"] = append(commands["start_command"], cfg.Cmd)
			commands["pre_deploy_command"] = append(commands["pre_deploy_command"], cfg.PreDeploy)
		} else if !store.IsNotFound(err) {
			return nil, err
		}
		for key, texts := range commands {
			for host, address := range addresses {
				if slices.ContainsFunc(texts, address.InText) {
					out[host] = append(out[host], s.Name+"."+key)
				}
			}
		}
	}
	rows, err := q.ListVariables(ctx, envID)
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		scope := links.Shared
		if v.ServiceID != nil {
			if scope = names[*v.ServiceID]; scope == "" {
				continue
			}
		}
		val, err := c.openValue(v.Value, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
		if err != nil {
			return nil, err
		}
		for host, address := range addresses {
			if val != nil && address.InVariable(v.Key, *val) {
				out[host] = append(out[host], scope+"."+v.Key)
			}
		}
	}
	for _, found := range out {
		slices.Sort(found)
	}
	return out, nil
}

// namesakes are the project's other environments with a service of ss's
// name: releases are copied between environments by it.
func (c *Core) namesakes(ctx context.Context, a Actor, ss svcScope) ([]string, error) {
	envs, err := c.store.ListEnvironments(ctx, ss.project.ID)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, e := range envs {
		if e.ID == ss.env.ID || e.Preview || !a.canSee(ss.project.OrgID, ss.project.ID, e.ID) {
			continue
		}
		s, err := c.store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: e.ID, Name: ss.svc.Name})
		if err == nil && s.ArchivedAt == nil {
			out = append(out, e.Name)
		} else if err != nil && !store.IsNotFound(err) {
			return nil, err
		}
	}
	return out, nil
}

// calls reports whether what runs with cfg has host as an address, in a
// variable or a command.
func calls(cfg relconfig.Config, host string) bool {
	address := links.NewHost(host)
	for k, v := range cfg.Env {
		// Dock's own name the service and where it is.
		if !strings.HasPrefix(k, "DOCK_") && address.InVariable(k, v) {
			return true
		}
	}
	return address.InText(cfg.Cmd) || address.InText(cfg.PreDeploy)
}

// namesThere are the names an environment's services and connections to
// shared databases have.
func (c *Core) namesThere(ctx context.Context, q *store.Queries, envID int64) (map[string]bool, error) {
	svcs, err := q.ListServices(ctx, envID)
	if err != nil {
		return nil, err
	}
	conns, err := q.ListEnvironmentConnections(ctx, envID)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, s := range svcs {
		names[s.Name] = true
	}
	for _, conn := range conns {
		names[conn.DatabaseConnection.Name], names[conn.DatabaseConnection.Host] = true, true
	}
	return names, nil
}

// stillCalled are the names target had before that a service or a job, or
// target itself with cfg, uses as an address: it answers to them until none
// does. A service counts with what it runs or deploys, and one that never
// deployed with its settings. A name another service or connection has
// now, or another service had after target, is that one's.
func (c *Core) stillCalled(ctx context.Context, q *store.Queries, target store.Service, svcs []store.Service, cfg relconfig.Config) ([]string, error) {
	places, err := q.ListServicePlaces(ctx, target.ID)
	if err != nil {
		return nil, err
	}
	if len(places) == 0 {
		return nil, nil
	}
	taken, err := c.namesThere(ctx, q, target.EnvironmentID)
	if err != nil {
		return nil, err
	}
	last, err := lastCalled(ctx, q, target.EnvironmentID)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, p := range places {
		if p.EnvironmentID != nil && *p.EnvironmentID == target.EnvironmentID && last[p.Name] == target.ID && !taken[p.Name] && !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	typed, err := c.byName(ctx, q, target.EnvironmentID, names...)
	if err != nil {
		return nil, err
	}
	configs, waiting := []relconfig.Config{cfg}, map[string]bool{}
	for _, s := range svcs {
		if s.ArchivedAt != nil {
			continue
		}
		jobs, err := q.ListServiceJobs(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		for _, j := range jobs {
			configs = append(configs, relconfig.Config{Cmd: j.Command})
		}
		if s.ID == target.ID {
			continue
		}
		waiting[s.Name] = true
		for _, get := range []func(context.Context, int64) (store.Release, error){q.GetActiveRelease, q.GetInFlightRelease} {
			r, err := get(ctx, s.ID)
			if store.IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			delete(waiting, s.Name)
			cfg, err := c.openConfig(r)
			if err != nil {
				return nil, err
			}
			configs = append(configs, cfg)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool {
		return !slices.ContainsFunc(configs, func(cfg relconfig.Config) bool { return calls(cfg, name) }) &&
			!slices.ContainsFunc(typed[name], func(at string) bool {
				scope, _, _ := strings.Cut(at, ".")
				return waiting[scope] || scope == links.Shared && len(waiting) > 0
			})
	}), nil
}

// lastCalled maps the names services had in an environment before to the
// one that had each last.
func lastCalled(ctx context.Context, q *store.Queries, envID int64) (map[string]int64, error) {
	places, err := q.ListEnvironmentPlaces(ctx, &envID)
	if err != nil {
		return nil, err
	}
	last := map[string]int64{}
	for _, p := range places {
		if p.EnvironmentID != nil && *p.EnvironmentID == envID {
			last[p.Name] = p.ServiceID
		}
	}
	return last, nil
}

// answersTo reports whether a service's container has name on its
// environment's network: the one that runs now, and the one that runs next,
// which is the one that deploys if any.
func (c *Core) answersTo(ctx context.Context, q *store.Queries, service int64, name string) (now, next bool, err error) {
	has := func(r store.Release, err error) (bool, error) {
		if err != nil {
			return false, err
		}
		cfg, err := c.openConfig(r)
		return slices.Contains(cfg.Aliases, name), err
	}
	if now, err = has(q.GetActiveRelease(ctx, service)); err != nil && !store.IsNotFound(err) {
		return false, false, err
	}
	if next, err = has(q.GetInFlightRelease(ctx, service)); store.IsNotFound(err) {
		return now, now, nil
	}
	return now, next, err
}

// earlierNames maps the names svcs, all of an environment, had before and
// still answer to, to what those are called now. A name another has now is
// that one's.
func (c *Core) earlierNames(ctx context.Context, q *store.Queries, svcs []store.Service) (map[string]string, error) {
	out := map[string]string{}
	for _, s := range svcs {
		if s.ArchivedAt != nil {
			continue
		}
		places, err := q.ListServicePlaces(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		for _, p := range places {
			if out[p.Name] != "" || slices.ContainsFunc(svcs, func(o store.Service) bool { return o.Name == p.Name }) {
				continue
			}
			if now, next, err := c.answersTo(ctx, q, s.ID, p.Name); err != nil {
				return nil, err
			} else if now || next {
				out[p.Name] = s.Name
			}
		}
	}
	return out, nil
}

// notAnswered refuses name for a new service, for a connection to a shared
// database, or for service itself, while another service of the environment
// that is called something else answers to it.
func (c *Core) notAnswered(ctx context.Context, q *store.Queries, envID, service int64, name string) error {
	svcs, err := q.ListServices(ctx, envID)
	if err != nil {
		return err
	}
	for _, s := range svcs {
		if s.ID == service || s.Name == name || s.ArchivedAt != nil {
			continue
		}
		if now, next, err := c.answersTo(ctx, q, s.ID, name); err != nil {
			return err
		} else if now || next {
			return conflict("%s answers to %s too, which it is or was called, for the services that use that name; point those at %s, then deploy %s again to free it", s.Name, name, s.Name, s.Name)
		}
	}
	return nil
}

// renamedSince says why r, a release of ss with cfg, can't run as it did:
// "db was renamed to orders-db". It is from before ss had its name, or from
// before another service it uses had its, or an address it has means nothing
// or another service now. It is "" for a release that can.
func (c *Core) renamedSince(ctx context.Context, q *store.Queries, ss svcScope, r store.Release, cfg relconfig.Config) (string, error) {
	places, err := q.ListEnvironmentPlaces(ctx, &ss.env.ID)
	if err != nil {
		return "", err
	}
	holders, err := nameHolders(ctx, q, ss.env.ID, places)
	if err != nil {
		return "", err
	}
	here := func(p store.ServicePlace) bool { return p.EnvironmentID != nil && *p.EnvironmentID == ss.env.ID }
	renamed := func(p store.ServicePlace) (string, error) {
		s, err := q.GetService(ctx, p.ServiceID)
		if s.EnvironmentID != ss.env.ID {
			return p.Name + " moved to another project", err
		}
		return fmt.Sprintf("%s was renamed to %s", p.Name, s.Name), err
	}
	if slices.ContainsFunc(places, func(p store.ServicePlace) bool {
		return p.ServiceID == ss.svc.ID && r.Number < p.NextRelease && !here(p)
	}) {
		return ss.svc.Name + " was in another project since", nil
	}
	own := slices.IndexFunc(places, func(p store.ServicePlace) bool { return p.ServiceID == ss.svc.ID && r.Number < p.NextRelease })
	if own >= 0 && places[own].Name != ss.svc.Name {
		return renamed(places[own])
	}
	// before says that t came after r, whose time is in whole seconds.
	before := func(t time.Time) bool { return r.CreatedAt.Before(t.Truncate(time.Second)) }
	gone, err := q.ListConnectionPlaces(ctx, ss.env.ID)
	if err != nil {
		return "", err
	}
	for _, g := range gone {
		now, taken := holders[g.Name]
		if taken && now.service != 0 && now.service != ss.svc.ID && !before(g.Since) && before(g.LeftAt) && calls(cfg, g.Name) {
			return g.Name + " was a shared database, disconnected", nil
		}
	}
	meant, last := map[string]store.ServicePlace{}, map[string]store.ServicePlace{}
	for _, p := range places {
		if !here(p) {
			continue
		}
		if _, ok := meant[p.Name]; !ok || !before(p.Since) {
			meant[p.Name] = p
		}
		last[p.Name] = p
	}
	for _, name := range slices.Sorted(maps.Keys(meant)) {
		p := meant[name]
		holder, taken := holders[name]
		switch {
		case name == ss.svc.Name || !calls(cfg, name):
			continue
		case taken && (!before(holder.since) || holder.service == p.ServiceID):
			continue
		case taken || last[name].ServiceID != p.ServiceID:
			return renamed(p)
		case p.ServiceID == ss.svc.ID:
			continue
		}
		s, err := q.GetService(ctx, p.ServiceID)
		if err != nil {
			return "", err
		}
		if _, answers, err := c.answersTo(ctx, q, p.ServiceID, name); err != nil {
			return "", err
		} else if !answers || s.EnvironmentID != ss.env.ID || r.CreatedAt.Before(p.LeftAt) {
			return renamed(p)
		}
	}
	return "", nil
}

// calledTime is a time a service had a name in an environment. A zero until
// is still going.
type calledTime struct {
	es           envScope
	name         string
	since, until *time.Time
}

// calledTimes are the times in which the service of es that is called name
// had each of its names, there or where it was before, so that what it did
// under an earlier one is told apart from what another service did under it,
// the latest first. An unknown service has one time, without bounds.
func (c *Core) calledTimes(ctx context.Context, es envScope, name string) ([]calledTime, error) {
	now := calledTime{es: es, name: name}
	places, err := c.store.ListEnvironmentPlaces(ctx, &es.env.ID)
	if err != nil || len(places) == 0 {
		return []calledTime{now}, err
	}
	s, err := c.store.GetServiceByName(ctx, store.GetServiceByNameParams{EnvironmentID: es.env.ID, Name: name})
	if store.IsNotFound(err) {
		return []calledTime{now}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []calledTime
	for _, p := range places {
		if p.ServiceID == s.ID && p.EnvironmentID != nil {
			at, err := c.envByID(ctx, *p.EnvironmentID)
			if err != nil {
				return nil, err
			}
			out = append(out, calledTime{es: at, name: p.Name, since: &p.Since, until: &p.LeftAt})
		}
		if p.Name == name && p.EnvironmentID != nil && *p.EnvironmentID == es.env.ID || p.ServiceID == s.ID {
			now.since = &p.LeftAt
		}
	}
	out = append(out, now)
	slices.Reverse(out)
	return out, nil
}
