package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/images"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/core/publicdomain"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/core/volumelocks"
	"github.com/NordTempo/tempoDock/internal/core/vulns"
	"github.com/NordTempo/tempoDock/internal/repoconfig"
	"github.com/NordTempo/tempoDock/internal/store"
)

const defaultPort = 8080

func (c *Core) sealConfig(cfg relconfig.Config, serviceID, number int64) ([]byte, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return c.box.Seal(b, releaseAAD(serviceID, number))
}

func (c *Core) openConfig(r store.Release) (relconfig.Config, error) {
	var cfg relconfig.Config
	b, err := c.box.Open(r.Config, releaseAAD(r.ServiceID, r.Number))
	if err != nil {
		return cfg, err
	}
	return cfg, json.Unmarshal(b, &cfg)
}

// resolveConfig is what a release of ss, as it is stored now, runs with:
// its settings, with repo's over them, and live's variables.
func (c *Core) resolveConfig(ctx context.Context, q *store.Queries, ss svcScope, repo *relconfig.Repo, live *liveVars) (relconfig.Config, error) {
	target := ss.svc
	repo.Apply(&target)
	env, err := live.service(ctx, target)
	if err != nil {
		return relconfig.Config{}, err
	}
	targetDomains, err := q.ListDomainsByService(ctx, target.ID)
	if err != nil {
		return relconfig.Config{}, err
	}
	hasPaths, err := q.ServiceHasPaths(ctx, target.ID)
	if err != nil {
		return relconfig.Config{}, err
	}

	cfg := relconfig.Config{
		Env:                env,
		Cmd:                target.StartCommand,
		Port:               servicePort(target),
		Published:          target.Port != 0 || len(targetDomains) > 0 || hasPaths || target.HealthCheckPath != "",
		Repo:               repo,
		HealthCheckPath:    target.HealthCheckPath,
		HealthCheckTimeout: int(target.HealthCheckTimeoutSeconds),
		MemoryMB:           int(target.MemoryMb),
		CPUs:               target.Cpus,
		Mounts:             []relconfig.Mount{},
		Aliases:            []string{target.Name},

		HealthCheckInterval:     cmp.Or(int(target.HealthCheckIntervalSeconds), relconfig.DefaultLivenessInterval),
		HealthCheckProbeTimeout: cmp.Or(int(target.HealthCheckProbeTimeoutSeconds), relconfig.DefaultProbeTimeout),
		HealthCheckRetries:      cmp.Or(int(target.HealthCheckRetries), relconfig.DefaultLivenessRetries),
		HealthCheckStartPeriod:  int(target.HealthCheckStartPeriodSeconds),
		PreDeploy:               target.PreDeployCommand,
		PreDeployTimeout:        int(target.PreDeployTimeoutSeconds),
		PreDeploySnapshot:       target.PreDeploySnapshot,
		SecurityHeaders:         target.SecurityHeaders,
	}
	if cfg.HealthCheckTimeout == 0 {
		cfg.HealthCheckTimeout = c.cfg.Defaults.HealthCheckTimeout
	}
	if cfg.HealthCheckStartPeriod == 0 {
		cfg.HealthCheckStartPeriod = cfg.HealthCheckTimeout
	}
	if t, ok := dbtemplates.Of(target); ok {
		cfg.HealthPort, cfg.HealthKind = t.Port, t.Health
	}
	if cfg.MemoryMB == 0 {
		cfg.MemoryMB = c.cfg.Defaults.MemoryMB
	}
	if cfg.CPUs == 0 {
		cfg.CPUs = c.cfg.Defaults.CPUs
	}
	vols, err := q.ListVolumes(ctx, target.ID)
	if err != nil {
		return relconfig.Config{}, err
	}
	for _, v := range vols {
		if !v.Pending {
			cfg.Mounts = append(cfg.Mounts, relconfig.Mount{Volume: v.Name, DockerName: v.DockerName, Path: v.MountPath})
		}
	}
	old, err := c.stillCalled(ctx, q, target, live.svcs, cfg)
	if err != nil {
		return relconfig.Config{}, err
	}
	cfg.Aliases = append(cfg.Aliases, old...)
	return cfg, nil
}

type envVars struct {
	es   envScope
	svcs []store.Service
	vars []store.Variable

	org []store.OrgVariable

	conns []store.ListEnvironmentConnectionsRow

	public map[int64]string
}

func loadEnvVars(ctx context.Context, q *store.Queries, es envScope, svcs []store.Service, vars []store.Variable) (envVars, error) {
	ev := envVars{es: es, svcs: svcs, vars: vars}
	var err error
	if ev.svcs == nil {
		if ev.svcs, err = q.ListServices(ctx, es.env.ID); err != nil {
			return ev, err
		}
	}
	if ev.vars == nil {
		if ev.vars, err = q.ListVariables(ctx, es.env.ID); err != nil {
			return ev, err
		}
	}
	if ev.org, err = q.ListOrgVariables(ctx, es.project.OrgID); err != nil {
		return ev, err
	}
	if ev.conns, err = q.ListEnvironmentConnections(ctx, es.env.ID); err != nil {
		return ev, err
	}
	domains, err := q.ListEnvironmentDomains(ctx, es.env.ID)
	if err != nil {
		return ev, err
	}
	ev.public = publicdomain.Pick(domains)
	return ev, nil
}

func (c *Core) envResolver(ev envVars, staged bool) (*resolver, error) {
	es := ev.es
	shared := map[string]string{}
	own := map[int64]map[string]string{}
	for _, v := range ev.vars {
		sealed := v.Value
		if staged {
			switch v.Pending {
			case "set":
				sealed = v.PendingValue
			case "unset":
				continue
			}
		}
		val, err := c.openValue(sealed, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key)
		if err != nil {
			return nil, err
		}
		if val == nil {
			continue
		}
		if v.ServiceID == nil {
			shared[v.Key] = *val
			continue
		}
		if own[*v.ServiceID] == nil {
			own[*v.ServiceID] = map[string]string{}
		}
		own[*v.ServiceID][v.Key] = *val
	}

	r := &resolver{env: es.String(), vars: map[string]map[string]string{sharedScope: shared}, done: map[string]string{}, visiting: map[string]bool{}}

	org := map[string]string{}
	for _, v := range ev.org {
		val, err := c.openValue(v.Value, orgVariableAAD(v.OrgID, v.Key), "org."+v.Key)
		if err != nil {
			return nil, err
		}
		org[v.Key] = *val
		r.done[orgScope+"."+v.Key] = *val
	}
	for _, s := range ev.svcs {
		if s.ArchivedAt != nil {
			continue
		}
		if next, err := pendingSettings(s); staged && err == nil && next != nil {
			s.Port = int64(next.Port)
		}
		vars := maps.Clone(shared)
		maps.Copy(vars, own[s.ID])

		vars["PORT"] = strconv.Itoa(servicePort(s))
		vars["DOCK_PROJECT"] = es.project.Name
		vars["DOCK_ENVIRONMENT"] = es.env.Name
		vars["DOCK_SERVICE"] = s.Name
		vars["DOCK_PRIVATE_DOMAIN"] = s.Name
		if host, ok := ev.public[s.ID]; ok {
			vars["DOCK_PUBLIC_DOMAIN"] = host
		}
		r.vars[s.Name] = vars
	}
	r.vars[orgScope] = org
	connected, err := c.shared.Variables(ev.conns)
	maps.Copy(r.vars, connected)
	return r, err
}

// liveVars is an environment's live variables for one transaction: read
// and decrypted when first needed, then kept for every release the
// transaction creates. Whoever changes a variable, a port or which
// services exist in that transaction calls changed.
type liveVars struct {
	c  *Core
	q  *store.Queries
	es envScope

	svcs []store.Service
	r    *resolver
}

func (c *Core) liveVars(q *store.Queries, es envScope) *liveVars {
	return &liveVars{c: c, q: q, es: es}
}

// changed makes the next use read the environment again.
func (l *liveVars) changed() { l.svcs, l.r = nil, nil }

// recheckLive compares variables that liveVars kept with the stored ones.
// Only this package's tests set it: they fail where changed was forgotten.
var recheckLive func(context.Context, *liveVars) error

func (l *liveVars) load(ctx context.Context) error {
	if l.r != nil {
		if recheckLive != nil {
			return recheckLive(ctx, l)
		}
		return nil
	}
	ev, err := loadEnvVars(ctx, l.q, l.es, nil, nil)
	if err != nil {
		return err
	}
	r, err := l.c.envResolver(ev, false)
	if err != nil {
		return err
	}
	l.svcs, l.r = ev.svcs, r
	return nil
}

// services resolves every service's variables, as resolver.services does.
func (l *liveVars) services(ctx context.Context) (envs map[int64]map[string]string, broken map[int64]error, err error) {
	if err := l.load(ctx); err != nil {
		return nil, nil, err
	}
	envs, broken = l.r.services(l.svcs)
	return envs, broken, nil
}

// service resolves the variables of s, at the port s says (its
// dock.toml's may differ from the stored one).
func (l *liveVars) service(ctx context.Context, s store.Service) (map[string]string, error) {
	if err := l.load(ctx); err != nil {
		return nil, err
	}
	return l.r.withPort(s.Name, servicePort(s)).service(s.Name)
}

func (c *Core) resolveLoaded(ev envVars, staged bool) (envs map[int64]map[string]string, broken map[int64]error, err error) {
	r, err := c.envResolver(ev, staged)
	if err != nil {
		return nil, nil, err
	}
	envs, broken = r.services(ev.svcs)
	return envs, broken, nil
}

func servicePort(s store.Service) int {
	if s.Port != 0 {
		return int(s.Port)
	}
	if t, ok := dbtemplates.Of(s); ok {
		return t.Port
	}
	return defaultPort
}

func (c *Core) allocateHostPort(ctx context.Context, q *store.Queries, serverID int64) (int64, error) {
	used, err := q.ListUsedHostPorts(ctx, serverID)
	if err != nil {
		return 0, err
	}
	taken := map[int64]bool{}
	for _, p := range used {
		taken[p] = true
	}

	for _, p := range c.heldPortsOn(serverID) {
		taken[p] = true
	}
	for p := int64(c.cfg.HostPorts.Min); p <= int64(c.cfg.HostPorts.Max); p++ {
		if !taken[p] {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free host port in %d-%d", c.cfg.HostPorts.Min, c.cfg.HostPorts.Max)
}

type releaseSpec struct {
	source apitypes.ReleaseSource

	from *store.Release

	// config, when set, is what a SourceConfig release runs with, instead of
	// the service's live settings and variables.
	config *relconfig.Config

	imageRef string

	upload string
	repo   *repoconfig.Config

	carried carried

	copied *copyStep

	applyStaged bool
	// routed says a domain or path is added once the release exists, so it
	// needs a published port already.
	routed bool
	// commit is the pushed commit an upload was fetched from (ADR 0018).
	// Releases that copy an image copy its commit instead.
	commit *apitypes.Commit

	done func(ok bool)

	pitrOff bool
	// pitrOnFailed, set on the restart that turns point-in-time restore
	// on, settles that turn when the release fails, before the old
	// release comes back.
	pitrOnFailed func(ctx context.Context, rel store.Release, oldStopped bool)
	// queued, when set, is called once the release exists, before it
	// deploys.
	queued func()

	autoFrom string

	// staged, when set, is what the deploy may take from the service's
	// staged changes (stagedFor); others refuse it.
	staged string
}

func (spec releaseSpec) takesStaged() bool {
	return spec.source == apitypes.SourceUpload || spec.source == apitypes.SourceImage || spec.applyStaged
}

var errNoActiveRelease = errors.New("service has no active release")

func (c *Core) startRelease(ctx context.Context, a Actor, ss svcScope, spec releaseSpec) (store.Release, error) {
	if ss.svc.ArchivedAt != nil {
		return store.Release{}, invalid("service %s is archived", ss)
	}

	if org, err := c.store.GetOrg(ctx, ss.project.OrgID); err != nil {
		return store.Release{}, err
	} else if org.SuspendedAt != nil {
		return store.Release{}, errSuspended(org.Slug, "deploying "+ss.String())
	}
	if err := c.canDeploy(ss.env); err != nil {
		return store.Release{}, err
	}
	if err := c.volumes.RestoreWriting(ss.public(), "deploy"); err != nil {
		return store.Release{}, err
	}

	var rel store.Release
	var deps []queuedRelease
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		live := c.liveVars(q, ss.envScope)
		var before map[int64]map[string]string
		if spec.takesStaged() {
			var err error
			if before, _, err = live.services(ctx); err != nil {
				return err
			}
		}
		var err error
		ss, rel, err = c.createRelease(ctx, q, a, ss, spec, live)
		if err != nil || before == nil {
			return err
		}
		deps, err = c.queueDependents(ctx, q, a, ss, before, live)
		return err
	})
	if store.IsUnique(err) {
		return rel, errf(apitypes.CodeDeployInProgress, "another deploy of %s just started; wait for it to finish", ss)
	}
	if err != nil {
		return rel, err
	}
	if spec.queued != nil {
		spec.queued()
	}
	c.launch(ctx, a, ss, rel, spec)
	if len(deps) > 0 {
		names := make([]string, len(deps))
		for i, d := range deps {
			c.launch(ctx, a, d.ss, d.rel, d.spec)
			names[i] = fmt.Sprintf("%s (release %d)", d.ss.svc.Name, d.rel.Number)
		}
		c.releaseEvent(ctx, ss, rel, "Redeploying "+strings.Join(names, ", ")+": they reference a variable this deploy changed")
	}
	return rel, nil
}

type queuedRelease struct {
	ss   svcScope
	rel  store.Release
	spec releaseSpec
}

func (c *Core) queueDependents(ctx context.Context, q *store.Queries, a Actor, ss svcScope, before map[int64]map[string]string, live *liveVars) ([]queuedRelease, error) {
	after, broken, err := live.services(ctx)
	if err != nil {
		return nil, err
	}
	svcs, err := q.ListServices(ctx, ss.env.ID)
	if err != nil {
		return nil, err
	}
	var out []queuedRelease
	for _, s := range svcs {
		if s.ID == ss.svc.ID || s.ArchivedAt != nil || maps.Equal(before[s.ID], after[s.ID]) {
			continue
		}
		if err := broken[s.ID]; err != nil {
			return nil, err
		}
		spec := releaseSpec{source: apitypes.SourceConfig}
		dss, rel, err := c.createRelease(ctx, q, a, svcScope{ss.envScope, s}, spec, live)
		switch {
		case errors.Is(err, errNoActiveRelease), CodeOf(err) == apitypes.CodeDeployInProgress:
			continue
		case err != nil:
			return nil, fmt.Errorf("release %s: %w", dss, err)
		}
		out = append(out, queuedRelease{dss, rel, spec})
	}
	return out, nil
}

func (c *Core) canDeploy(env store.Environment) error {
	if c.ctx.Err() != nil {
		return errf(apitypes.CodeConflict, "the daemon is shutting down; try again in a moment")
	}
	_, err := c.runtimeFor(env.ServerID)
	return err
}

// createRelease queues a release of ss, taking the staged changes spec
// says. live is the transaction's; what the release changes in it is
// marked.
func (c *Core) createRelease(ctx context.Context, q *store.Queries, a Actor, ss svcScope, spec releaseSpec, live *liveVars) (svcScope, store.Release, error) {
	var rel store.Release
	if r, err := q.GetInFlightRelease(ctx, ss.svc.ID); err == nil {
		return ss, rel, deployInProgress(ss, r)
	}

	if err := c.volumes.RestoreWriting(ss.public(), "deploy"); err != nil {
		return ss, rel, err
	}

	svc, err := q.GetService(ctx, ss.svc.ID)
	if err != nil {
		return ss, rel, err
	}
	if err := stillIn(ss, svc); err != nil {
		return ss, rel, err
	}
	if svc.ArchivedAt != nil {
		return ss, rel, invalid("service %s is archived", ss)
	}
	if spec.autoFrom != "" {

		env, err := q.GetEnvironment(ctx, ss.env.ID)
		if err != nil {
			return ss, rel, err
		}
		switch {
		case svc.AutoUpdate == 0:
			return ss, rel, conflict("automatic image updates of %s were turned off", ss)
		case svc.StoppedAt != nil:
			return ss, rel, conflict("%s was stopped; it isn't updated while stopped", ss)
		case lockHolds(env, now()) && env.LockPeople:
			return ss, rel, conflict("%s was frozen; it isn't updated while frozen", ss.envScope)
		}
		if active, err := q.GetActiveRelease(ctx, svc.ID); err != nil || active.ImageRef != spec.autoFrom {
			return ss, rel, conflict("%s was deployed again since the update was decided; the next daily check looks again", ss)
		}
		if pc, err := c.pendingChanges(ctx, q, ss.envScope, false); err != nil || pc.CountFor(svc.Name) > 0 {
			return ss, rel, conflict("%s has staged changes, which an update would take live; apply or discard them, and the next daily check updates it", ss)
		}
	}
	if spec.staged != "" {
		if err := sameStaged(ctx, q, svcScope{ss.envScope, svc}, spec.staged); err != nil {
			return ss, rel, err
		}
	}
	ss.svc = svc
	ch := spec.carried
	takesStaged := spec.takesStaged()
	if svc.Staged == "create" && !takesStaged {
		// Restore copies, restarts and rollbacks don't apply staged changes, so
		// they'd run a service whose creation isn't applied (ADR 0049).
		return ss, rel, invalid("service %s is staged, not created yet; apply the environment's changes (`dock apply`) or deploy it", ss)
	}
	if takesStaged {

		res, err := applyPending(ctx, q, ss.env.ID, &ss.svc.ID)
		if err != nil {
			return ss, rel, err
		}
		if own := res.own[ss.svc.ID]; own != nil {
			live.changed()
			ch.Variables = append(slices.Clone(ch.Variables), own.Variables...)
			ch.Volumes = append(slices.Clone(ch.Volumes), own.Volumes...)
			if own.Settings != nil {
				ch.Settings = own.Settings
			}
		}
		if ss.svc, err = q.GetService(ctx, ss.svc.ID); err != nil {
			return ss, rel, err
		}
	}
	number, err := q.NextReleaseNumber(ctx, ss.svc.ID)
	if err != nil {
		return ss, rel, err
	}
	params := store.CreateReleaseParams{ServiceID: ss.svc.ID, Number: number, Source: string(spec.source), CreatedBy: a.Name}
	before := settingsOf(ss.svc)
	var repo *relconfig.Repo
	commit := spec.commit
	switch spec.source {
	case apitypes.SourceImage:
		params.ImageRef = spec.imageRef
		if params.ImageRef == "" {
			params.ImageRef = ss.svc.Image
		}
		if params.ImageRef == "" {
			return ss, rel, invalid("no image given and service %s has no image setting", ss)
		}
		if err := images.ValidateRef(params.ImageRef, c.images.Registry(), &c.pulls); err != nil {
			return ss, rel, err
		}

		if ss.svc, err = setServiceImage(ctx, q, ss.svc, params.ImageRef); err != nil {
			return ss, rel, err
		}
	case apitypes.SourceUpload:
		params.ImageRef = ss.public().BuildTag(number)
		repo = relconfig.RepoOf(spec.repo)

		if ss.svc, err = setServiceImage(ctx, q, ss.svc, ""); err != nil {
			return ss, rel, err
		}
	case apitypes.SourceConfig:
		active, err := q.GetActiveRelease(ctx, ss.svc.ID)
		if store.IsNotFound(err) {
			return ss, rel, errNoActiveRelease
		}
		if err != nil {
			return ss, rel, err
		}
		params.ImageRef, params.ImageID = active.ImageRef, active.ImageID
		params.ImageDigest, params.BuiltOnServerID = active.ImageDigest, active.BuiltOnServerID
		activeCfg, err := c.openConfig(active)
		if err != nil {
			return ss, rel, err
		}
		repo = activeCfg.Repo
		commit = commitOf(active)
	case apitypes.SourcePromote:
		p := spec.copied
		params.ImageRef, params.ImageID = p.imageRef, p.imageID
		params.ImageDigest, params.BuiltOnServerID = p.from.ImageDigest, p.from.BuiltOnServerID
		fromCfg, err := c.openConfig(p.from)
		if err != nil {
			return ss, rel, err
		}
		repo = fromCfg.Repo
		if repo != nil && p.ownCommand {
			repo.StartCommand = ""
		}
		commit = commitOf(p.from)
	default:
	}

	ch = ch.withImage(before, settingsOf(ss.svc))
	if params.Carried, err = ch.encode(); err != nil {
		return ss, rel, err
	}
	var cfg relconfig.Config
	if spec.from != nil {
		commit = commitOf(*spec.from)
		params.FromRelease = spec.from.Number
		params.ImageRef, params.ImageID = spec.from.ImageRef, spec.from.ImageID
		params.ImageDigest, params.BuiltOnServerID = spec.from.ImageDigest, spec.from.BuiltOnServerID
		if cfg, err = c.openConfig(*spec.from); err != nil {
			return ss, rel, err
		}
		renamed, err := c.renamedSince(ctx, q, ss, *spec.from, cfg)
		if err != nil {
			return ss, rel, err
		}
		if renamed == "" {
			err = c.renewLogins(ctx, q, ss, &cfg)
		} else {
			cfg, err = c.resolveConfig(ctx, q, ss, cfg.Repo, live)
		}
		if err != nil {
			return ss, rel, err
		}
		// The names it answered to then may be another's now.
		svcs, err := q.ListServices(ctx, ss.env.ID)
		if err != nil {
			return ss, rel, err
		}
		old, err := c.stillCalled(ctx, q, ss.svc, svcs, cfg)
		if err != nil {
			return ss, rel, err
		}
		cfg.Aliases = append([]string{ss.svc.Name}, old...)
	} else if spec.config != nil {
		cfg = *spec.config
	} else if cfg, err = c.resolveConfig(ctx, q, ss, repo, live); err != nil {
		return ss, rel, err
	}
	cfg.Published = cfg.Published || spec.routed
	params.SecurityHeaders = cfg.SecurityHeaders
	if err := notStillCopied(ctx, q, ss, cfg.Env); err != nil {
		return ss, rel, err
	}

	if params.Config, err = c.sealConfig(cfg, params.ServiceID, params.Number); err != nil {
		return ss, rel, err
	}
	if cfg.Published {
		if params.HostPort, err = c.allocateHostPort(ctx, q, ss.env.ServerID); err != nil {
			return ss, rel, err
		}
	}
	if spec.source == apitypes.SourcePromote {
		rel, err = q.CreateCopiedRelease(ctx, store.CreateCopiedReleaseParams{
			ServiceID: params.ServiceID, Number: params.Number, ImageRef: params.ImageRef, ImageID: params.ImageID,
			ImageDigest: params.ImageDigest, BuiltOnServerID: params.BuiltOnServerID, PromotedFromReleaseID: spec.copied.from.ID,
			Config: params.Config, HostPort: params.HostPort, CreatedBy: params.CreatedBy, Carried: params.Carried,
			SecurityHeaders: params.SecurityHeaders,
		})
	} else {
		rel, err = q.CreateRelease(ctx, params)
	}
	if err != nil || commit == nil {
		return ss, rel, err
	}
	rel.CommitSha, rel.CommitMessage, rel.CommitAuthor = commit.SHA, commit.Message, commit.Author
	err = q.SetReleaseCommit(ctx, store.SetReleaseCommitParams{
		CommitSha: commit.SHA, CommitMessage: commit.Message, CommitAuthor: commit.Author, ID: rel.ID,
	})
	return ss, rel, err
}

func (c *Core) launch(ctx context.Context, a Actor, ss svcScope, rel store.Release, spec releaseSpec) {
	c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Release %d queued by %s (%s)", rel.Number, a.Name, rel.Source))
	c.publishRelease(ctx, ss, rel)
	if rel.CommitSha != "" {
		c.gitDeployStart(ss, rel)
	}
	// Tracked before it starts, so it can be canceled from the moment it
	// is queued (ADR 0086).
	dctx, run := c.deploys.track(c.ctx, rel.ID)
	c.wg.Add(1)
	c.goCaught("deploying a release", func() { c.deploy(dctx, run, ss, rel, spec) })
}

func setServiceImage(ctx context.Context, q *store.Queries, s store.Service, image string) (store.Service, error) {
	if s.Image == image {
		return s, nil
	}
	return q.UpdateService(ctx, store.UpdateServiceParams{
		Image: image, Port: s.Port, HealthCheckPath: s.HealthCheckPath, HealthCheckTimeoutSeconds: s.HealthCheckTimeoutSeconds,
		StartCommand: s.StartCommand, DockerfilePath: s.DockerfilePath, BuildCommand: s.BuildCommand,
		MemoryMb: s.MemoryMb, Cpus: s.Cpus,
		HealthCheckIntervalSeconds: s.HealthCheckIntervalSeconds, HealthCheckProbeTimeoutSeconds: s.HealthCheckProbeTimeoutSeconds,
		HealthCheckRetries: s.HealthCheckRetries, HealthCheckStartPeriodSeconds: s.HealthCheckStartPeriodSeconds,
		PreDeployCommand: s.PreDeployCommand, PreDeployTimeoutSeconds: s.PreDeployTimeoutSeconds, PreDeploySnapshot: s.PreDeploySnapshot,
		SecurityHeaders: s.SecurityHeaders, ID: s.ID,
	})
}

func deployInProgress(ss svcScope, r store.Release) error {
	return &Error{
		Code: apitypes.CodeDeployInProgress, Release: r.Number,
		Msg: fmt.Sprintf("release %d of %s is already deploying (%s); wait for it to finish", r.Number, ss, r.Status),
	}
}

// volumesHost is core as the volume locks' volumelocks.Host.
type volumesHost struct{ c *Core }

var _ volumelocks.Host = volumesHost{}

func (h volumesHost) NotMoving(ctx context.Context, e scope.Env, what string) error {
	return h.c.notMoving(ctx, envScope{project: e.Project, env: e.Env}, what)
}

func (h volumesHost) DeployInProgress(s scope.Service, r store.Release) error {
	return deployInProgress(privateScope(s), r)
}

// DeployImage deploys a prebuilt image (default: the service's image
// setting), taking the service's staged changes with it.
//
// One that a locked environment holds for approval is pinned first
// (holdImage): approving deploys the digest the image named when asked.
func (c *Core) DeployImage(ctx context.Context, a Actor, ref ServiceRef, req apitypes.DeployImageRequest) (apitypes.Release, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "deploying")
	if le, ok := errors.AsType[*LockedError](err); ok && le.files(a) {
		return apitypes.Release{}, c.holdImage(ctx, le, ss, req.Image)
	}
	if err != nil {
		return apitypes.Release{}, err
	}
	rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceImage, imageRef: req.Image})
	if err != nil {
		return apitypes.Release{}, err
	}
	c.audit(ctx, a, "release.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("release %d from image %s", rel.Number, rel.ImageRef))
	return c.toRelease(ctx, ss, rel, false)
}

// DeploySource streams a source tarball (tar or tar.gz) to disk, then builds
// and deploys it. Uploads larger than maxBytes fail with CodeTooLarge.
//
// A token's upload into a locked environment is checked and held as an
// access request instead (holdSource); approved, it deploys.
func (c *Core) DeploySource(ctx context.Context, a Actor, ref ServiceRef, body io.Reader, maxBytes int64) (apitypes.Release, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "deploying")
	if le, ok := errors.AsType[*LockedError](err); ok && a.Kind == "token" && a.TokenID != 0 {
		return apitypes.Release{}, c.holdSource(ctx, a, le, ref, body, maxBytes)
	}
	if err != nil {
		return apitypes.Release{}, err
	}
	rel, err := c.deploySource(ctx, a, ss, func() (io.ReadCloser, error) { return io.NopCloser(body), nil }, maxBytes, releaseSpec{})
	if err != nil {
		return apitypes.Release{}, err
	}
	c.audit(ctx, a, "release.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("release %d from source upload", rel.Number))
	return c.toRelease(ctx, ss, rel, false)
}

func (c *Core) deploySource(ctx context.Context, a Actor, ss svcScope, open func() (io.ReadCloser, error), maxBytes int64, spec releaseSpec) (store.Release, error) {

	if ss.svc.ArchivedAt != nil {
		return store.Release{}, invalid("service %s is archived", ss)
	}
	srv, err := c.store.GetServer(ctx, ss.env.ServerID)
	if err != nil {
		return store.Release{}, err
	}
	if _, err := c.runtimeFor(srv.ID); err != nil {
		return store.Release{}, err
	}
	if _, _, err := c.builders.Pick(ctx, srv, ss.envScope.public()); err != nil {
		return store.Release{}, err
	}
	done, err := c.beginUpload(ss)
	if err != nil {
		return store.Release{}, err
	}

	defer done()
	if r, err := c.store.GetInFlightRelease(ctx, ss.svc.ID); err == nil {
		return store.Release{}, deployInProgress(ss, r)
	}
	body, err := open()
	if err != nil {
		return store.Release{}, err
	}
	path, repo, err := c.saveUpload(body, maxBytes)
	_ = body.Close()
	if err != nil {
		return store.Release{}, err
	}
	spec.source, spec.upload, spec.repo = apitypes.SourceUpload, path, repo
	rel, err := c.startRelease(ctx, a, ss, spec)
	if err != nil {
		_ = os.Remove(path)
		return store.Release{}, err
	}
	return rel, nil
}

// uploading reports whether source of a service is coming in.
func (c *Core) uploading(serviceID int64) bool {
	c.uploadsMu.Lock()
	defer c.uploadsMu.Unlock()
	_, busy := c.uploads[serviceID]
	return busy
}

const (
	maxConcurrentUploads = 4
	maxOrgUploads        = 2
)

func (c *Core) beginUpload(ss svcScope) (done func(), err error) {
	c.uploadsMu.Lock()
	defer c.uploadsMu.Unlock()
	org := ss.project.OrgID
	own := 0
	for _, o := range c.uploads {
		if o == org {
			own++
		}
	}
	_, busy := c.uploads[ss.svc.ID]
	switch {
	case busy:
		return nil, errf(apitypes.CodeDeployInProgress, "an upload to %s is already in progress; wait for it to finish", ss)
	case own >= maxOrgUploads:
		return nil, errf(apitypes.CodeConflict, "%d uploads of this organization are already in progress; try again when one has finished", own)
	case len(c.uploads) >= maxConcurrentUploads:
		return nil, errf(apitypes.CodeConflict, "%d uploads are already in progress on this server; try again in a moment", len(c.uploads))
	}
	c.uploads[ss.svc.ID] = org
	return func() {
		c.uploadsMu.Lock()
		delete(c.uploads, ss.svc.ID)
		c.uploadsMu.Unlock()
	}, nil
}

func (c *Core) saveUpload(body io.Reader, maxBytes int64) (string, *repoconfig.Config, error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	path := filepath.Join(c.cfg.DataDir, "uploads", hex.EncodeToString(b)+".tar")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", nil, err
	}
	in := &uploadReader{r: io.LimitReader(body, maxBytes+1)}
	out := &uploadWriter{w: f}
	rc, found, rcErr := repoconfig.FromTar(io.TeeReader(in, out))
	if in.err == nil && out.err == nil {

		_, err = io.Copy(out, in)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = cmp.Or(in.err, out.err)
	}
	fail := func(err error) (string, *repoconfig.Config, error) {
		_ = os.Remove(path)
		return "", nil, err
	}
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):

		return fail(invalid("the upload stopped sending and was cut off; deploy again"))
	case err != nil:
		return fail(fmt.Errorf("receive upload: %w", err))
	case in.n > maxBytes:
		return fail(errf(apitypes.CodeTooLarge, "upload is larger than the server's limit of %d MB; add large files to .dockerignore or deploy a prebuilt image", maxBytes>>20))
	case in.n == 0:
		return fail(invalid("upload is empty"))
	case errors.Is(rcErr, repoconfig.ErrNotArchive):
		return fail(invalid("upload is not a tar or tar.gz archive"))
	case rcErr != nil:
		return fail(invalid("%s: %v", repoconfig.FileName, rcErr))
	case !found:
		return path, nil, nil
	}
	return path, &rc, nil
}

type uploadReader struct {
	r   io.Reader
	n   int64
	err error
}

func (u *uploadReader) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	u.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && u.err == nil {
		u.err = err
	}
	return n, err
}

type uploadWriter struct {
	w   io.Writer
	err error
}

func (u *uploadWriter) Write(p []byte) (int, error) {
	n, err := u.w.Write(p)
	if err != nil && u.err == nil {
		u.err = err
	}
	return n, err
}

// Rollback creates a new release from an earlier release's image and
// resolved config, through the same health-checked path. One from before
// the service, or one it uses, was renamed gets today's variables and
// settings with the old image: its own name what no longer answers.
func (c *Core) Rollback(ctx context.Context, a Actor, ref ServiceRef, number int64) (apitypes.Release, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "rolling back")
	if err != nil {
		return apitypes.Release{}, err
	}
	if err := notMovingData(ctx, c.store.Queries, ss.envScope); err != nil {
		return apitypes.Release{}, err
	}
	from, err := c.releaseByNumber(ctx, ss, number)
	if err != nil {
		return apitypes.Release{}, err
	}
	if from.Status != string(apitypes.ReleaseSuperseded) && from.Status != string(apitypes.ReleaseActive) {
		return apitypes.Release{}, invalid("release %d never went live (status %s); roll back to a release that served traffic", number, from.Status)
	}
	cfg, err := c.openConfig(from)
	if err != nil {
		return apitypes.Release{}, err
	}
	// What it puts back names services as they are called until it is done.
	c.renameMu.Lock()
	defer c.renameMu.Unlock()
	renamed, err := c.renamedSince(ctx, c.store.Queries, ss, from, cfg)
	if err != nil {
		return apitypes.Release{}, err
	}
	var undo carried
	var shared []string
	var settings *apitypes.ServiceSettings
	if renamed == "" {
		if undo, shared, settings, err = c.rollbackVariables(ctx, ss, from, cfg); err != nil {
			return apitypes.Release{}, err
		}
	}

	live := settingsOf(ss.svc)
	if settings != nil {
		settings.Image = live.Image
		if *settings != live {
			undo.Settings = &carriedSettings{Old: live, New: *settings}
		}
	}
	rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceRollback, from: &from, carried: undo})
	if err != nil {
		return apitypes.Release{}, err
	}
	summary := fmt.Sprintf("release %d rolls back to release %d", rel.Number, number)
	if renamed != "" {
		note := fmt.Sprintf("%s after release %d: its image runs with today's variables and settings", renamed, number)
		c.releaseEvent(ctx, ss, rel, note)
		summary += "; " + note
	}
	if undo.Settings != nil {
		if err := c.store.Tx(ctx, func(q *store.Queries) error { return setSettings(ctx, q, ss.svc.ID, undo.Settings.New) }); err != nil {
			return apitypes.Release{}, err
		}
		note := fmt.Sprintf("%s's settings are release %d's again: %s", ss.svc.Name, number, describeSettings(live, undo.Settings.New))
		c.releaseEvent(ctx, ss, rel, note)
		summary += "; " + note
	}
	if len(undo.Variables) > 0 {
		if err := c.store.Tx(ctx, func(q *store.Queries) error { return setLiveVariables(ctx, q, ss.env.ID, undo) }); err != nil {
			return apitypes.Release{}, err
		}
		keys := make([]string, len(undo.Variables))
		for i, v := range undo.Variables {
			keys[i] = v.Key
		}
		note := fmt.Sprintf("%s's variables are release %d's again: %s", ss.svc.Name, number, strings.Join(keys, ", "))
		c.releaseEvent(ctx, ss, rel, note)
		summary += "; " + note
	}
	if len(shared) > 0 {
		c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Release %d used older shared %s; the next deploy uses the current values", number, strings.Join(shared, ", ")))
	}
	c.audit(ctx, a, "release.rollback", &ss.project, &ss.env, ss.String(), summary)
	return c.toRelease(ctx, ss, rel, false)
}

func (c *Core) rollbackVariables(ctx context.Context, ss svcScope, from store.Release, cfg relconfig.Config) (undo carried, shared []string, settings *apitypes.ServiceSettings, err error) {
	since, err := c.store.ListReleasesSince(ctx, store.ListReleasesSinceParams{ServiceID: ss.svc.ID, Number: from.Number})
	if err != nil {
		return carried{}, nil, nil, err
	}
	places, err := c.store.ListEnvironmentPlaces(ctx, &ss.env.ID)
	if err != nil {
		return carried{}, nil, nil, err
	}
	svcs, err := c.store.ListServices(ctx, ss.env.ID)
	if err != nil {
		return carried{}, nil, nil, err
	}
	before := map[string][]byte{}
	at := map[string]time.Time{}
	var order []string
	seenShared := map[string]bool{}
	for _, r := range since {
		if r.Status != string(apitypes.ReleaseActive) && r.Status != string(apitypes.ReleaseSuperseded) {
			continue
		}
		ch, err := decodeCarried(r.Carried)
		if err != nil {
			return carried{}, nil, nil, fmt.Errorf("read release %d's changes: %w", r.Number, err)
		}
		if ch.Settings != nil && settings == nil {
			settings = new(ch.Settings.Old)
		}
		for _, v := range ch.Variables {
			switch {
			case v.ServiceID == nil:
				if !seenShared[v.Key] {
					seenShared[v.Key] = true
					shared = append(shared, v.Key)
				}
			case *v.ServiceID != ss.svc.ID:
			default:
				if _, ok := before[v.Key]; !ok {
					before[v.Key], at[v.Key] = v.Old, r.CreatedAt
					order = append(order, v.Key)
				}
			}
		}
	}
	for _, k := range order {
		cur, err := c.store.GetVariable(ctx, store.GetVariableParams{EnvironmentID: ss.env.ID, ServiceID: &ss.svc.ID, Key: k})
		if err != nil && !store.IsNotFound(err) {
			return carried{}, nil, nil, err
		}
		if bytes.Equal(cur.Value, before[k]) {
			continue
		}
		aad := variableAAD(ss.env.ID, &ss.svc.ID, k)
		if val, err := c.openValue(before[k], aad, k); err != nil {
			return carried{}, nil, nil, err
		} else if val != nil {
			now, gone := calledLater(ss.env.ID, places, svcs, at[k], *val)
			if ran, ok := cfg.Env[k]; gone && ok {
				now = ran
			}
			if now != *val {
				if before[k], err = c.box.Seal([]byte(now), aad); err != nil {
					return carried{}, nil, nil, err
				}
			}
		}
		undo.Variables = append(undo.Variables, carriedVar{ServiceID: &ss.svc.ID, Key: k, Old: cur.Value, New: before[k]})
	}
	slices.Sort(shared)
	return undo, shared, settings, nil
}

func setLiveVariables(ctx context.Context, q *store.Queries, envID int64, ch carried) error {
	for _, v := range ch.Variables {
		cur, err := q.GetVariable(ctx, store.GetVariableParams{EnvironmentID: envID, ServiceID: v.ServiceID, Key: v.Key})
		missing := store.IsNotFound(err)
		if err != nil && !missing {
			return err
		}
		switch {
		case missing && v.New == nil:
		case missing:
			err = q.InsertLiveVariable(ctx, store.InsertLiveVariableParams{EnvironmentID: envID, ServiceID: v.ServiceID, Key: v.Key, Value: v.New, UpdatedAt: now()})
		case v.New == nil && cur.Pending != "set":
			err = q.DeleteVariable(ctx, cur.ID)
		default:
			err = q.RestoreVariable(ctx, store.RestoreVariableParams{Value: v.New, Pending: cur.Pending, PendingValue: cur.PendingValue, UpdatedAt: now(), ID: cur.ID})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Restart creates a new release identical to the active one.
func (c *Core) Restart(ctx context.Context, a Actor, ref ServiceRef) (apitypes.Release, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "restarting")
	if err != nil {
		return apitypes.Release{}, err
	}
	active, err := c.restartable(ctx, ss)
	if err != nil {
		return apitypes.Release{}, err
	}
	rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceRestart, from: &active})
	if err != nil {
		return apitypes.Release{}, err
	}
	c.audit(ctx, a, "release.restart", &ss.project, &ss.env, ss.String(), fmt.Sprintf("release %d restarts release %d", rel.Number, active.Number))
	return c.toRelease(ctx, ss, rel, false)
}

// Redeploy creates a release of the active one's image with the
// service's current variables, settings and domains, without a build.
// Staged changes stay staged.
func (c *Core) Redeploy(ctx context.Context, a Actor, ref ServiceRef) (apitypes.Release, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "redeploying")
	if err != nil {
		return apitypes.Release{}, err
	}
	rel, err := c.startRelease(ctx, a, ss, releaseSpec{source: apitypes.SourceConfig})
	if errors.Is(err, errNoActiveRelease) {
		return apitypes.Release{}, invalid("service %s has no active release to redeploy; deploy it first", ss)
	}
	if err != nil {
		return apitypes.Release{}, err
	}
	c.audit(ctx, a, "release.deploy", &ss.project, &ss.env, ss.String(), fmt.Sprintf("release %d redeploys the same image with the current variables", rel.Number))
	return c.toRelease(ctx, ss, rel, false)
}

func (c *Core) restartable(ctx context.Context, ss svcScope) (store.Release, error) {
	active, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return active, invalid("service %s has no active release to restart; deploy it first", ss)
	}
	return active, err
}

// ListReleases returns a service's releases, newest first.
func (c *Core) ListReleases(ctx context.Context, a Actor, ref ServiceRef, limit int) ([]apitypes.Release, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing releases")
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := c.store.ListReleases(ctx, store.ListReleasesParams{ServiceID: ss.svc.ID, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	diags, err := c.diagnosisRefs(ctx, ss.svc.ID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Release, 0, len(rows))
	for _, r := range rows {
		rel, err := c.toReleaseWith(ctx, ss, r, false, diags)
		if err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	return out, nil
}

// GetRelease returns one release with its progress events.
func (c *Core) GetRelease(ctx context.Context, a Actor, ref ServiceRef, number int64) (apitypes.Release, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "reading releases")
	if err != nil {
		return apitypes.Release{}, err
	}
	r, err := c.releaseByNumber(ctx, ss, number)
	if err != nil {
		return apitypes.Release{}, err
	}
	out, err := c.toRelease(ctx, ss, r, true)
	if err != nil {
		return out, err
	}
	if r.ImageScanID != nil {
		if scan, err := c.store.GetImageScan(ctx, *r.ImageScanID); err == nil {
			scan = c.vulns.NetOne(ctx, ss.project.OrgID, scan, vulns.Use{Project: ss.project.ID, Service: ss.svc.ID})
			s := vulns.ToImageScan(scan, r.ImageRef)
			out.Scan = &s
		}
	}
	return out, nil
}

func (c *Core) releaseByNumber(ctx context.Context, ss svcScope, number int64) (store.Release, error) {
	r, err := c.store.GetReleaseByNumber(ctx, store.GetReleaseByNumberParams{ServiceID: ss.svc.ID, Number: number})
	if store.IsNotFound(err) {
		return r, notFound("release %d of %s not found", number, ss)
	}
	return r, err
}

func (c *Core) toRelease(ctx context.Context, ss svcScope, r store.Release, withEvents bool) (apitypes.Release, error) {
	return c.toReleaseWith(ctx, ss, r, withEvents, nil)
}

func (c *Core) toReleaseWith(ctx context.Context, ss svcScope, r store.Release, withEvents bool, diags map[int64]*apitypes.DiagnosisRef) (apitypes.Release, error) {
	out := apitypes.Release{
		ID: r.ID, Number: r.Number, Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
		Status: releaseStatus(r), Source: apitypes.ReleaseSource(r.Source), FromRelease: r.FromRelease,
		ImageRef: r.ImageRef, ImageID: r.ImageID, ImageDigest: r.ImageDigest, PinnedRef: r.PinnedRef, Error: r.Error, ErrorCode: apitypes.ErrorCode(r.ErrorCode),
		CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt, Commit: commitOf(r),

		LogsKept: r.LogsServerID != nil ||
			(r.Status == string(apitypes.ReleaseFailed) && r.ContainerID != "" && !r.HistoryTrimmed),
	}
	cfg, err := c.openConfig(r)
	if err != nil {
		return out, fmt.Errorf("release %d config: %w", r.ID, err)
	}
	out.Config = apitypes.ReleaseConfig{
		Port: cfg.Port, Published: cfg.Published, StartCommand: cfg.Cmd, HealthCheckPath: cfg.HealthCheckPath,
		PreDeployCommand: cfg.PreDeploy, PreDeploySnapshot: cfg.PreDeploySnapshot, SecurityHeaders: cfg.SecurityHeaders,
		MemoryMB: cfg.MemoryMB, CPUs: cfg.CPUs, VariableKeys: slices.Sorted(maps.Keys(cfg.Env)),
		Mounts: make([]apitypes.VolumeMount, 0, len(cfg.Mounts)), FromRepoFile: cfg.Repo.Fields(),
	}
	if r.ValuesElsewhere {
		out.Config.VariableKeys = []string{}
	}
	for _, m := range cfg.Mounts {
		out.Config.Mounts = append(out.Config.Mounts, apitypes.VolumeMount{Volume: m.Volume, Path: m.Path})
	}
	switch releaseStatus(r) {
	case apitypes.ReleaseFailed, apitypes.ReleaseActive, apitypes.ReleaseSuperseded:
		// Why it failed, or why it crash looped while live (ADR 0071).
		if diags != nil {
			out.Diagnosis = diags[r.ID]
		} else if out.Diagnosis, err = c.diagnosisRef(ctx, r.ID); err != nil {
			return out, err
		}
	default:
	}
	if withEvents {
		evs, err := c.store.ListReleaseEvents(ctx, r.ID)
		if err != nil {
			return out, err
		}
		if out.NewErrors, err = c.errorIssues.NewInRelease(ctx, r.ServiceID, r.Number); err != nil {
			return out, err
		}
		out.Events = make([]apitypes.ReleaseEvent, 0, len(evs))
		for _, e := range evs {
			out.Events = append(out.Events, apitypes.ReleaseEvent{Seq: e.ID, ReleaseNumber: r.Number, Message: e.Message, CreatedAt: e.CreatedAt})
		}
	}
	return out, nil
}

func summarize(r store.Release) *apitypes.ReleaseSummary {
	return &apitypes.ReleaseSummary{
		Number: r.Number, Status: releaseStatus(r), Source: apitypes.ReleaseSource(r.Source),
		ImageRef: r.ImageRef, ImageID: r.ImageID, Error: r.Error, ErrorCode: apitypes.ErrorCode(r.ErrorCode),
		CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, Commit: commitOf(r),
	}
}

func (c *Core) releaseEvent(ctx context.Context, ss svcScope, r store.Release, msg string) {
	row, err := c.store.AddReleaseEvent(ctx, store.AddReleaseEventParams{ReleaseID: r.ID, Message: msg, CreatedAt: now()})
	if err != nil {
		c.log.Error("write release event", "release", r.ID, "err", err)
		return
	}
	c.log.Info(msg, "service", ss.String())
	c.publish(ss, apitypes.Event{
		Type:         apitypes.EventReleaseEvent,
		ReleaseEvent: &apitypes.ReleaseEvent{Seq: row.ID, ReleaseNumber: r.Number, Message: msg, CreatedAt: row.CreatedAt},
	})
}

func (c *Core) publishRelease(ctx context.Context, ss svcScope, r store.Release) {
	rel, err := c.toRelease(ctx, ss, r, false)
	if err != nil {
		c.log.Error("publish release", "release", r.ID, "err", err)
		return
	}
	rollbackTo, err := c.rollbackTargets(ctx, ss.svc.ID)
	if err != nil {
		c.log.Error("publish release: rollback target", "release", r.ID, "err", err)
	}
	c.publish(ss, apitypes.Event{Type: apitypes.EventRelease, Release: &rel, RollbackTo: rollbackTo[ss.svc.ID]})
	if !rel.Status.Done() || r.FinishedAt != nil && now().Sub(*r.FinishedAt) < time.Minute {

		c.bus.publish(busEvent{ev: apitypes.Event{Type: apitypes.EventDeployQueue}})
	}
}

func (c *Core) publish(ss svcScope, ev apitypes.Event) {
	c.publishTo(ss, ev, secretsNone)
}

func (c *Core) publishTo(ss svcScope, ev apitypes.Event, view secretsView) {
	ev.Project, ev.Environment, ev.Service = ss.project.Name, ss.env.Name, ss.svc.Name
	c.bus.publish(busEvent{orgID: ss.project.OrgID, projectID: ss.project.ID, envID: ss.env.ID, envKind: perms.EnvKind(ss.env), serviceID: ss.svc.ID, ev: ev, secrets: view})
}
