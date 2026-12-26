package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/sorted"
	"github.com/NordTempo/tempoDock/internal/store"
)

// GetChanges returns an environment's staged changes as a diff.
func (c *Core) GetChanges(ctx context.Context, a Actor, ref EnvRef, reveal bool) (apitypes.PendingChanges, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeRead, "viewing staged changes")
	if err != nil {
		return apitypes.PendingChanges{}, err
	}
	if reveal {
		if err := a.requireReveal(es); err != nil {
			return apitypes.PendingChanges{}, err
		}
	}
	return c.pendingChanges(ctx, c.store.Queries, es, reveal)
}

// ApplyChanges applies an environment's staged changes and starts config
// releases for the affected running services.
func (c *Core) ApplyChanges(ctx context.Context, a Actor, ref EnvRef) (apitypes.AppliedChanges, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeDeploy, "applying staged changes")
	if err != nil {
		return apitypes.AppliedChanges{}, err
	}
	return c.applyEnv(ctx, a, es, nil)
}

// DiscardChanges drops the selected staged changes of an environment, or
// all of them when nothing is selected. It is all or nothing: selecting a
// change that isn't staged discards nothing.
func (c *Core) DiscardChanges(ctx context.Context, a Actor, ref EnvRef, sel apitypes.DiscardChangesRequest) (apitypes.PendingChanges, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeDeploy, "discarding staged changes")
	if err != nil {
		return apitypes.PendingChanges{}, err
	}
	var summary string
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if !sel.Empty() {
			s, err := discardSelected(ctx, q, es, sel)
			summary = s
			return err
		}
		before, _, _, err := c.stagedChanges(ctx, q, es, false)
		if err != nil || before.Count == 0 {
			return err
		}
		summary = fmt.Sprintf("discarded %d staged changes", before.Count)
		if err := q.SetEnvironmentApplyError(ctx, store.SetEnvironmentApplyErrorParams{ApplyError: "", ID: es.env.ID}); err != nil {
			return err
		}
		vars, err := q.ListVariables(ctx, es.env.ID)
		if err != nil {
			return err
		}
		for _, v := range vars {
			if err := discardVariable(ctx, q, v); err != nil {
				return err
			}
		}
		if err := q.ClearEnvironmentPendingSettings(ctx, es.env.ID); err != nil {
			return err
		}
		vols, err := q.ListEnvironmentVolumes(ctx, es.env.ID)
		if err != nil {
			return err
		}
		for _, v := range vols {
			if v.Pending {
				if err := q.DeleteVolume(ctx, v.ID); err != nil {
					return err
				}
			}
		}
		if err := q.DeleteEnvironmentStagedDomains(ctx, es.env.ID); err != nil {
			return err
		}
		svcs, err := q.ListServices(ctx, es.env.ID)
		if err != nil {
			return err
		}
		for _, s := range svcs {
			switch s.Staged {
			case "create":
				if err := discardStagedService(ctx, q, es.env.ID, s.ID); err != nil {
					return err
				}
			case "archive":
				if err := q.SetServiceStaged(ctx, store.SetServiceStagedParams{Staged: "", ID: s.ID}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return apitypes.PendingChanges{}, err
	}
	if summary != "" {
		c.audit(ctx, a, "changes.discard", &es.project, &es.env, es.String(), summary)
	}
	return c.pendingChanges(ctx, c.store.Queries, es, false)
}

func discardVariable(ctx context.Context, q *store.Queries, v store.Variable) error {
	switch {
	case v.Pending == "":
		return nil
	case v.Value == nil:
		return q.DeleteVariable(ctx, v.ID)
	default:
		return q.SetVariablePending(ctx, store.SetVariablePendingParams{Pending: "", PendingValue: nil, UpdatedAt: now(), ID: v.ID})
	}
}

func discardSelected(ctx context.Context, q *store.Queries, es envScope, sel apitypes.DiscardChangesRequest) (string, error) {
	svcs, err := q.ListServices(ctx, es.env.ID)
	if err != nil {
		return "", err
	}
	byName := map[string]store.Service{}
	for _, s := range svcs {
		byName[s.Name] = s
	}
	service := func(name string) (store.Service, error) {
		s, ok := byName[name]
		if !ok {
			return s, notFound("service %q not found in %s", name, es)
		}
		return s, nil
	}
	var done []string

	vars, err := q.ListVariables(ctx, es.env.ID)
	if err != nil {
		return "", err
	}
	for _, ref := range sel.Variables {
		var owner *int64
		label := ref.Key + " (shared)"
		if ref.Service != "" {
			s, err := service(ref.Service)
			if err != nil {
				return "", err
			}
			owner, label = &s.ID, ref.Key+" ("+s.Name+")"
		}
		i := slices.IndexFunc(vars, func(v store.Variable) bool {
			return v.Key == ref.Key && v.Pending != "" && ((owner == nil && v.ServiceID == nil) ||
				(owner != nil && v.ServiceID != nil && *v.ServiceID == *owner))
		})
		if i < 0 {
			return "", notFound("variable %s has no staged change in %s", label, es)
		}
		if err := discardVariable(ctx, q, vars[i]); err != nil {
			return "", err
		}
		vars[i].Pending = ""
		done = append(done, "variable "+label)
	}

	staged := map[string]*apitypes.ServiceSettings{}
	for _, ref := range sel.Settings {
		s, err := service(ref.Service)
		if err != nil {
			return "", err
		}
		next, ok := staged[s.Name]
		if !ok {
			if next, err = pendingSettings(s); err != nil {
				return "", err
			}
			staged[s.Name] = next
		}
		live := settingsOf(s)
		if next == nil || !slices.ContainsFunc(settingChanges(s.Name, live, *next), func(ch apitypes.SettingChange) bool { return ch.Field == ref.Field }) {
			return "", notFound("setting %s of %s has no staged change", ref.Field, s.Name)
		}
		revertSetting(next, live, ref.Field)
		done = append(done, "setting "+ref.Field+" ("+s.Name+")")
	}
	for name, next := range staged {
		s := byName[name]
		var value *string
		if *next != settingsOf(s) {
			b, err := json.Marshal(next)
			if err != nil {
				return "", err
			}
			v := string(b)
			value = &v
		}
		if err := q.SetPendingSettings(ctx, store.SetPendingSettingsParams{PendingSettings: value, ID: s.ID}); err != nil {
			return "", err
		}
	}

	for _, ref := range sel.Volumes {
		s, err := service(ref.Service)
		if err != nil {
			return "", err
		}
		vols, err := q.ListVolumes(ctx, s.ID)
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(vols, func(v store.Volume) bool { return v.Name == ref.Name && v.Pending })
		if i < 0 {
			return "", notFound("volume %s of %s is not staged", ref.Name, s.Name)
		}
		if err := q.DeleteVolume(ctx, vols[i].ID); err != nil {
			return "", err
		}
		done = append(done, "volume "+ref.Name+" ("+s.Name+")")
	}

	if len(sel.Domains) > 0 {
		domains, err := q.ListEnvironmentStagedDomains(ctx, es.env.ID)
		if err != nil {
			return "", err
		}
		for _, ref := range sel.Domains {
			i := slices.IndexFunc(domains, func(d store.ListEnvironmentStagedDomainsRow) bool {
				return d.ServiceName == ref.Service && d.Hostname == ref.Hostname
			})
			if i < 0 {
				return "", notFound("domain %q of %s has no staged change", ref.Hostname, ref.Service)
			}
			if err := q.DeleteStagedDomain(ctx, domains[i].ID); err != nil {
				return "", err
			}
			done = append(done, "domain "+cmp.Or(ref.Hostname, "(generated)")+" ("+ref.Service+")")
		}
	}
	for _, name := range sel.Services {
		s, err := service(name)
		if err != nil {
			return "", err
		}
		switch s.Staged {
		case "create":

			if err := discardStagedService(ctx, q, es.env.ID, s.ID); err != nil {
				return "", err
			}
			done = append(done, "service "+s.Name+" (created)")
		case "archive":
			if err := q.SetServiceStaged(ctx, store.SetServiceStagedParams{Staged: "", ID: s.ID}); err != nil {
				return "", err
			}
			done = append(done, "service "+s.Name+" (archive)")
		default:
			return "", notFound("service %s has no staged creation or archive", s.Name)
		}
	}
	return "discarded staged " + strings.Join(done, ", "), nil
}

func revertSetting(next *apitypes.ServiceSettings, live apitypes.ServiceSettings, field string) {
	switch field {
	case "image":
		next.Image = live.Image
	case "port":
		next.Port = live.Port
	case "health_check_path":
		next.HealthCheckPath = live.HealthCheckPath
	case "health_check_timeout_seconds":
		next.HealthCheckTimeoutSeconds = live.HealthCheckTimeoutSeconds
	case "start_command":
		next.StartCommand = live.StartCommand
	case "dockerfile_path":
		next.DockerfilePath = live.DockerfilePath
	case "build_command":
		next.BuildCommand = live.BuildCommand
	case "memory_mb":
		next.MemoryMB = live.MemoryMB
	case "cpus":
		next.CPUs = live.CPUs
	case "health_check_interval_seconds":
		next.HealthCheckIntervalSeconds = live.HealthCheckIntervalSeconds
	case "health_check_probe_timeout_seconds":
		next.HealthCheckProbeTimeoutSeconds = live.HealthCheckProbeTimeoutSeconds
	case "health_check_retries":
		next.HealthCheckRetries = live.HealthCheckRetries
	case "health_check_start_period_seconds":
		next.HealthCheckStartPeriodSeconds = live.HealthCheckStartPeriodSeconds
	case "pre_deploy_command":
		next.PreDeployCommand = live.PreDeployCommand
	case "pre_deploy_timeout_seconds":
		next.PreDeployTimeoutSeconds = live.PreDeployTimeoutSeconds
	case "pre_deploy_snapshot":
		next.PreDeploySnapshot = live.PreDeploySnapshot
	case "security_headers":
		next.SecurityHeaders = live.SecurityHeaders
	}
}

func (c *Core) changeResult(ctx context.Context, a Actor, es envScope, apply bool) (apitypes.ChangeResult, error) {
	var out apitypes.ChangeResult
	if apply {
		applied, err := c.applyEnv(ctx, a, es, nil)
		if err != nil {
			return out, err
		}
		out.Applied = &applied
	}
	var err error
	out.Pending, err = c.pendingChanges(ctx, c.store.Queries, es, false)
	return out, err
}

type applied struct {
	count int

	services map[int64]bool

	shared []carriedVar
	own    map[int64]*carried

	created   []int64
	archive   []int64
	deploying []int64
}

func (a *applied) ownOf(serviceID int64) *carried {
	if a.own[serviceID] == nil {
		a.own[serviceID] = &carried{}
	}
	return a.own[serviceID]
}

// restageDeploying stages the changes again of services that are deploying,
// so nothing in the apply, a reference to one of them included, sees
// values that don't go live. Those services are a.deploying.
func (a *applied) restageDeploying(ctx context.Context, q *store.Queries, envID int64) error {
	for _, id := range slices.Sorted(maps.Keys(a.own)) {
		if _, err := q.GetInFlightRelease(ctx, id); store.IsNotFound(err) {
			continue
		} else if err != nil {
			return err
		}
		n, err := restageIn(ctx, q, envID, id, *a.own[id])
		if err != nil {
			return err
		}
		a.count -= n
		delete(a.own, id)
		a.deploying = append(a.deploying, id)
	}
	return nil
}

func applyPending(ctx context.Context, q *store.Queries, envID int64, only *int64) (applied, error) {
	res := applied{services: map[int64]bool{}, own: map[int64]*carried{}}
	vars, err := q.ListVariables(ctx, envID)
	if err != nil {
		return res, err
	}
	for _, v := range vars {
		if v.Pending == "" || (only != nil && (v.ServiceID == nil || *v.ServiceID != *only)) {
			continue
		}
		cv := carriedVar{ServiceID: v.ServiceID, Key: v.Key, Old: v.Value}
		if v.Pending == "unset" {
			err = q.DeleteVariable(ctx, v.ID)
		} else {
			cv.New = v.PendingValue
			err = q.ApplyVariable(ctx, v.ID)
		}
		if err != nil {
			return res, err
		}
		res.count++
		if v.ServiceID == nil {
			res.shared = append(res.shared, cv)
		} else {
			own := res.ownOf(*v.ServiceID)
			own.Variables = append(own.Variables, cv)
			res.services[*v.ServiceID] = res.services[*v.ServiceID] || false
		}
	}
	svcs, err := q.ListServices(ctx, envID)
	if err != nil {
		return res, err
	}
	var vols []store.Volume
	if only != nil {
		vols, err = q.ListVolumes(ctx, *only)
	} else {
		vols, err = q.ListEnvironmentVolumes(ctx, envID)
	}
	if err != nil {
		return res, err
	}
	staged := false
	for _, s := range svcs {
		if only != nil && s.ID != *only {
			continue
		}
		switch {
		case s.Staged == "create":
			if err := q.SetServiceStaged(ctx, store.SetServiceStagedParams{Staged: "", ID: s.ID}); err != nil {
				return res, err
			}
			res.count++
			res.created = append(res.created, s.ID)
		case s.Staged == "archive" && only == nil:
			res.count++
			res.archive = append(res.archive, s.ID)
		}
		next, err := pendingSettings(s)
		if err != nil {
			return res, err
		}
		if next != nil {
			staged = true
			live := settingsOf(s)
			if err := setSettings(ctx, q, s.ID, *next); err != nil {
				return res, err
			}
			res.count += len(settingChanges(s.Name, live, *next))
			res.ownOf(s.ID).Settings = &carriedSettings{Old: live, New: *next}

			release, err := settingsRelease(ctx, q, s.ID, live, *next)
			if err != nil {
				return res, err
			}
			if release {
				res.services[s.ID] = res.services[s.ID] || (next.Image != live.Image && next.Image != "")
			}
		}
	}
	for _, v := range vols {
		if v.Pending {
			if err := q.ApplyVolume(ctx, v.ID); err != nil {
				return res, err
			}
			res.count++
			own := res.ownOf(v.ServiceID)
			own.Volumes = append(own.Volumes, v.ID)
			res.services[v.ServiceID] = res.services[v.ServiceID] || false
		}
	}
	switch {
	case !staged:
	case only != nil:
		err = q.SetPendingSettings(ctx, store.SetPendingSettingsParams{PendingSettings: nil, ID: *only})
	default:
		err = q.ClearEnvironmentPendingSettings(ctx, envID)
	}
	return res, err
}

// settingsRelease reports whether applying settings next over live needs a
// release of the service: not when only what the next build uses changes,
// nor when the only change is to the image it serves already.
func settingsRelease(ctx context.Context, q *store.Queries, serviceID int64, live, next apitypes.ServiceSettings) (bool, error) {
	buildOnly := live
	buildOnly.DockerfilePath, buildOnly.BuildCommand = next.DockerfilePath, next.BuildCommand
	if buildOnly == next {
		return false, nil
	}
	imageOnly := live
	imageOnly.Image = next.Image
	if imageOnly != next || next.Image == "" {
		return true, nil
	}
	serving, err := servesImage(ctx, q, serviceID, next.Image)
	return !serving, err
}

func servesImage(ctx context.Context, q *store.Queries, serviceID int64, image string) (bool, error) {
	active, err := q.GetActiveRelease(ctx, serviceID)
	if store.IsNotFound(err) {
		return false, nil
	}
	return err == nil && active.ImageRef == image, err
}

// applyEnv applies all staged changes in an environment and queues a
// release for every affected service that has an active release: those
// with changes of their own, and those whose resolved variables change,
// through shared variables or references to another service's
// (`${{postgres.DATABASE_URL}}`), however indirect. Both happen in one
// transaction, so no change goes live without a release carrying it: a
// crash after the commit leaves queued releases, which recovery fails
// and whose changes it stages again. A service that is deploying already
// is skipped and its own changes stay staged, for the services that refer
// to it too. Once it is committed, every release it queued starts, whatever
// fails after that. While the server is offline, an apply that would
// release anything is refused.
//
// Staged structure from project files (ADR 0049) goes live in the same
// transaction: services whose staged creation it applies get their first
// release if they run from an image (in firstDeployOrder; deps is a
// project file's depends_on, nil otherwise), and services staged for
// archiving are archived (that needs admin). Staged domain changes run
// last, each through the code `dock domain` uses.
func (c *Core) applyEnv(ctx context.Context, a Actor, es envScope, deps map[string][]string) (apitypes.AppliedChanges, error) {
	out := apitypes.AppliedChanges{Releases: []apitypes.Release{}, Skipped: []string{}}
	type queued struct {
		ss   svcScope
		rel  store.Release
		spec releaseSpec
	}
	var (
		res      applied
		jobs     []queued
		archived []archivedService
	)
	cantDeploy := c.canDeploy(es.env)
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		jobs, archived = nil, nil
		if err := q.SetEnvironmentApplyError(ctx, store.SetEnvironmentApplyErrorParams{ApplyError: "", ID: es.env.ID}); err != nil {
			return err
		}
		live := c.liveVars(q, es)
		before, _, err := live.services(ctx)
		if err != nil {
			return err
		}
		if res, err = applyPending(ctx, q, es.env.ID, nil); err != nil || res.count == 0 {
			return err
		}
		if len(res.archive) > 0 {
			if err := a.checkEnvAccess(apitypes.ScopeAdmin, "applying staged changes that archive a service", es.project, es.env); err != nil {
				return err
			}
		}
		if err := res.restageDeploying(ctx, q, es.env.ID); err != nil {
			return err
		}
		live.changed()
		after, broken, err := live.services(ctx)
		if err != nil {
			return err
		}
		svcs, err := q.ListServices(ctx, es.env.ID)
		if err != nil {
			return err
		}
		domains, err := q.ListEnvironmentStagedDomains(ctx, es.env.ID)
		if err != nil {
			return err
		}
		routed := map[int64]bool{}
		for _, d := range domains {
			if d.Action == "add" && d.RedirectTo == "" {
				routed[d.ServiceID] = true
			}
		}
		queue := func(s store.Service, spec releaseSpec) error {
			spec.routed = routed[s.ID]
			ss, rel, err := c.createRelease(ctx, q, a, svcScope{es, s}, spec, live)
			switch {
			case errors.Is(err, errNoActiveRelease):
				return nil
			case CodeOf(err) == apitypes.CodeDeployInProgress:
				out.Skipped = append(out.Skipped, s.Name)
				return nil
			case err != nil:
				return fmt.Errorf("release %s: %w", ss, err)
			case cantDeploy != nil:
				return cantDeploy
			}
			jobs = append(jobs, queued{ss, rel, spec})
			return nil
		}
		var first []store.Service
		for _, s := range svcs {
			if slices.Contains(res.archive, s.ID) {
				if err := q.SetServiceStaged(ctx, store.SetServiceStagedParams{Staged: "", ID: s.ID}); err != nil {
					return err
				}
				live.changed()
				as, ok, err := archiveTx(ctx, q, svcScope{es, s})
				if err != nil {
					return err
				}
				if ok {
					archived = append(archived, as)
				}
				continue
			}
			if slices.Contains(res.deploying, s.ID) {
				out.Skipped = append(out.Skipped, s.Name)
				continue
			}
			if _, own := res.services[s.ID]; s.ArchivedAt != nil || !own && maps.Equal(before[s.ID], after[s.ID]) && !slices.Contains(res.created, s.ID) {
				continue
			}

			if err := broken[s.ID]; err != nil {
				return err
			}
			if slices.Contains(res.created, s.ID) {

				if s.Image != "" || s.Template != "" {
					first = append(first, s)
				}
				continue
			}
			spec := releaseSpec{source: apitypes.SourceConfig, carried: res.carriedBy(s.ID)}
			if res.services[s.ID] {
				spec.source, spec.imageRef = apitypes.SourceImage, s.Image
			}
			if err := queue(s, spec); err != nil {
				return err
			}
		}
		for _, s := range firstDeployOrder(first, deps) {
			if err := queue(s, releaseSpec{source: apitypes.SourceImage, carried: res.carriedBy(s.ID)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return apitypes.AppliedChanges{}, err
	}
	ctx = context.WithoutCancel(ctx)
	if len(archived) > 0 {
		notes, _ := c.finishArchive(ctx, archived)
		c.regUpkeep.MaybePrune()
		for _, as := range archived {
			c.audit(ctx, a, "service.archive", &as.project, &as.env, as.String(), archiveSummary("archived service (staged); volumes kept", notes))
		}
	}
	for _, j := range jobs {
		c.launch(ctx, a, j.ss, j.rel, j.spec)
	}
	domains, err := c.store.ListEnvironmentStagedDomains(ctx, es.env.ID)
	if err != nil || res.count+len(domains) == 0 {
		return out, err
	}
	for _, j := range jobs {
		r, err := c.toRelease(ctx, j.ss, j.rel, false)
		if err != nil {
			return out, err
		}
		out.Releases = append(out.Releases, r)
	}
	n := c.applyStagedDomains(ctx, a, es, domains, &out)
	c.audit(ctx, a, "changes.apply", &es.project, &es.env, es.String(),
		fmt.Sprintf("applied %d staged changes; started %d releases", res.count+n, len(out.Releases)))
	return out, nil
}

func (c *Core) applyStagedDomains(ctx context.Context, a Actor, es envScope, domains []store.ListEnvironmentStagedDomainsRow, out *apitypes.AppliedChanges) int {
	n := 0
	// Another service gets a hostname once the one that has it gave it up,
	// and a path needs its domain.
	turn := func(d store.ListEnvironmentStagedDomainsRow) int {
		switch path := strings.Contains(d.Hostname, "/"); {
		case path && d.Action == "remove":
			return 0
		case d.Action == "remove":
			return 1
		case path:
			return 3
		}
		return 2
	}
	sorted.StableBy(domains, func(x, y store.ListEnvironmentStagedDomainsRow) int { return cmp.Compare(turn(x), turn(y)) })
	for _, d := range domains {
		ref := ServiceRef{es.project.Name, es.env.Name, d.ServiceName}
		host, path, isPath := strings.Cut(d.Hostname, "/")
		var err error
		switch {
		case isPath && d.Action == "remove":
			err = c.RemovePath(ctx, a, ref, host, path)
		case isPath:
			_, err = c.sendPath(ctx, a, ref, apitypes.SetPathRequest{Hostname: host, Path: path, StripPrefix: d.StripPrefix, Move: true}, false)
		case d.Action == "remove":
			err = c.RemoveDomain(ctx, a, ref, d.Hostname)
		case d.Generated:
			_, err = c.GenerateDomain(ctx, a, ref)
		default:
			_, err = c.AddDomain(ctx, a, ref, apitypes.AddDomainRequest{Hostname: d.Hostname, RedirectTo: d.RedirectTo})
		}
		if err != nil {
			what := d.Hostname
			if d.Generated {
				what = "a generated domain"
			}
			out.Failed = append(out.Failed, fmt.Sprintf("domain %s of %s (%s): %v", what, d.ServiceName, d.Action, err))
			continue
		}
		if err := c.store.DeleteStagedDomain(ctx, d.ID); err != nil {
			c.log.Error("drop applied staged domain", "domain", d.Hostname, "err", err)
		}
		n++
	}
	return n
}

func (c *Core) stagedChanges(ctx context.Context, q *store.Queries, es envScope, reveal bool) (apitypes.PendingChanges, []store.Service, []store.Variable, error) {
	out := apitypes.PendingChanges{
		Project: es.project.Name, Environment: es.env.Name,
		Variables: []apitypes.VariableChange{}, Settings: []apitypes.SettingChange{}, Volumes: []apitypes.VolumeAddition{},
		Services: []apitypes.ServiceStaging{}, Domains: []apitypes.DomainStaging{},
	}
	svcs, err := q.ListServices(ctx, es.env.ID)
	if err != nil {
		return out, nil, nil, err
	}
	vols, err := q.ListEnvironmentVolumes(ctx, es.env.ID)
	if err != nil {
		return out, nil, nil, err
	}
	staged := map[int64][]store.Volume{}
	for _, v := range vols {
		if v.Pending {
			staged[v.ServiceID] = append(staged[v.ServiceID], v)
		}
	}
	modes := map[int64]apitypes.AccessMode{}
	if slices.ContainsFunc(svcs, func(s store.Service) bool { return s.Staged == "create" }) {
		protected, err := q.ListEnvironmentAccess(ctx, es.env.ID)
		if err != nil {
			return out, nil, nil, err
		}
		for _, r := range protected {
			modes[r.ServiceID] = apitypes.AccessMode(r.Mode)
		}
	}
	svcNames := map[int64]string{}
	for _, s := range svcs {
		svcNames[s.ID] = s.Name
		switch s.Staged {
		case "create":
			out.Services = append(out.Services, apitypes.ServiceStaging{Service: s.Name, Action: apitypes.ChangeAdd, Summary: stagedSummary(s, modes[s.ID])})
		case "archive":
			out.Services = append(out.Services, apitypes.ServiceStaging{Service: s.Name, Action: apitypes.ChangeRemove})
		}
		next, err := pendingSettings(s)
		if err != nil {
			return out, nil, nil, err
		}
		if next != nil {
			out.Settings = append(out.Settings, settingChanges(s.Name, settingsOf(s), *next)...)
		}
		for _, v := range staged[s.ID] {
			out.Volumes = append(out.Volumes, apitypes.VolumeAddition{Service: s.Name, Name: v.Name, MountPath: v.MountPath})
		}
	}
	vars, err := q.ListVariables(ctx, es.env.ID)
	if err != nil {
		return out, nil, nil, err
	}
	for _, v := range vars {
		if v.Pending == "" {
			continue
		}
		vc := apitypes.VariableChange{Key: v.Key, Scope: apitypes.ScopeEnvironment, Action: variableAction(v)}
		if v.ServiceID != nil {
			vc.Scope, vc.Service = apitypes.ScopeService, svcNames[*v.ServiceID]
		}
		if reveal {
			if vc.Old, err = c.openValue(v.Value, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key); err != nil {
				return out, nil, nil, err
			}
			if vc.New, err = c.openValue(v.PendingValue, variableAAD(v.EnvironmentID, v.ServiceID, v.Key), v.Key); err != nil {
				return out, nil, nil, err
			}
		}
		out.Variables = append(out.Variables, vc)
	}
	domains, err := q.ListEnvironmentStagedDomains(ctx, es.env.ID)
	if err != nil {
		return out, nil, nil, err
	}
	for _, d := range domains {
		out.Domains = append(out.Domains, apitypes.DomainStaging{
			Service: d.ServiceName, Hostname: d.Hostname, Action: apitypes.ChangeAction(d.Action), Generated: d.Generated, RedirectTo: d.RedirectTo, StripPrefix: d.StripPrefix,
		})
	}
	out.Count = len(out.Variables) + len(out.Settings) + len(out.Volumes) + len(out.Services) + len(out.Domains)
	out.Affected, out.Redeploys = []string{}, []string{}
	return out, svcs, vars, nil
}

func (c *Core) pendingChanges(ctx context.Context, q *store.Queries, es envScope, reveal bool) (apitypes.PendingChanges, error) {
	out, svcs, vars, err := c.stagedChanges(ctx, q, es, reveal)
	if err != nil || out.Count == 0 {
		return out, err
	}
	env, err := q.GetEnvironment(ctx, es.env.ID)
	if err != nil {
		return out, err
	}
	out.LastFailure = env.ApplyError

	own := map[string]bool{}
	for _, v := range out.Variables {
		own[v.Service] = true
	}
	for _, s := range out.Settings {
		own[s.Service] = true
	}
	for _, v := range out.Volumes {
		own[v.Service] = true
	}
	for _, sv := range out.Services {
		own[sv.Service] = true
	}
	for _, d := range out.Domains {
		own[d.Service] = true
	}

	ev, err := loadEnvVars(ctx, q, es, svcs, vars)
	if err != nil {
		return out, err
	}
	live, _, err := c.resolveLoaded(ev, false)
	if err != nil {
		return out, err
	}
	next, broken, err := c.resolveLoaded(ev, true)
	if err != nil {
		return out, err
	}
	actives, err := q.ListEnvironmentActiveReleases(ctx, es.env.ID)
	if err != nil {
		return out, err
	}
	running := map[int64]bool{}
	for _, r := range actives {
		running[r.ServiceID] = true
	}
	staged := map[string]apitypes.ChangeAction{}
	for _, sv := range out.Services {
		staged[sv.Service] = sv.Action
	}
	carries := map[string]bool{}
	for _, v := range out.Variables {
		carries[v.Service] = true
	}
	for _, v := range out.Volumes {
		carries[v.Service] = true
	}
	for _, s := range svcs {
		if s.ArchivedAt != nil || !own[s.Name] && broken[s.ID] == nil && maps.Equal(live[s.ID], next[s.ID]) {
			continue
		}
		out.Affected = append(out.Affected, s.Name)
		switch staged[s.Name] {
		case apitypes.ChangeRemove:
		case apitypes.ChangeAdd:
			if s.Image != "" || s.Template != "" {
				out.Redeploys = append(out.Redeploys, s.Name)
			}
		default:
			if !running[s.ID] {
				continue
			}
			release := carries[s.Name] || broken[s.ID] != nil || !maps.Equal(live[s.ID], next[s.ID])
			if !release {
				settings, err := pendingSettings(s)
				if err != nil {
					return out, err
				}
				if settings != nil {
					if release, err = settingsRelease(ctx, q, s.ID, settingsOf(s), *settings); err != nil {
						return out, err
					}
				}
			}
			if release {
				out.Redeploys = append(out.Redeploys, s.Name)
			}
		}
	}
	return out, nil
}

func variableAction(v store.Variable) apitypes.ChangeAction {
	switch {
	case v.Pending == "unset":
		return apitypes.ChangeRemove
	case v.Value == nil:
		return apitypes.ChangeAdd
	default:
		return apitypes.ChangeUpdate
	}
}

func (c *Core) openValue(sealed []byte, aad secrets.AAD, key string) (*string, error) {
	if sealed == nil {
		return nil, nil
	}
	b, err := c.box.Open(sealed, aad)
	if err != nil {
		c.log.Error("secrets: a variable's value doesn't open", "key", key, "err", err)
		return nil, conflict("variable %s's stored value doesn't decrypt here (it was corrupted, or moved from another variable); set it again", key)
	}
	s := string(b)
	return &s, nil
}

func settingChanges(service string, old, next apitypes.ServiceSettings) []apitypes.SettingChange {
	fields := []struct {
		name     string
		old, new string
	}{
		{"image", old.Image, next.Image},
		{"port", strconv.Itoa(old.Port), strconv.Itoa(next.Port)},
		{"health_check_path", old.HealthCheckPath, next.HealthCheckPath},
		{"health_check_timeout_seconds", strconv.Itoa(old.HealthCheckTimeoutSeconds), strconv.Itoa(next.HealthCheckTimeoutSeconds)},
		{"start_command", old.StartCommand, next.StartCommand},
		{"dockerfile_path", old.DockerfilePath, next.DockerfilePath},
		{"build_command", old.BuildCommand, next.BuildCommand},
		{"memory_mb", strconv.Itoa(old.MemoryMB), strconv.Itoa(next.MemoryMB)},
		{"cpus", strconv.FormatFloat(old.CPUs, 'g', -1, 64), strconv.FormatFloat(next.CPUs, 'g', -1, 64)},
		{"health_check_interval_seconds", strconv.Itoa(old.HealthCheckIntervalSeconds), strconv.Itoa(next.HealthCheckIntervalSeconds)},
		{"health_check_probe_timeout_seconds", strconv.Itoa(old.HealthCheckProbeTimeoutSeconds), strconv.Itoa(next.HealthCheckProbeTimeoutSeconds)},
		{"health_check_retries", strconv.Itoa(old.HealthCheckRetries), strconv.Itoa(next.HealthCheckRetries)},
		{"health_check_start_period_seconds", strconv.Itoa(old.HealthCheckStartPeriodSeconds), strconv.Itoa(next.HealthCheckStartPeriodSeconds)},
		{"pre_deploy_command", old.PreDeployCommand, next.PreDeployCommand},
		{"pre_deploy_timeout_seconds", strconv.Itoa(old.PreDeployTimeoutSeconds), strconv.Itoa(next.PreDeployTimeoutSeconds)},
		{"pre_deploy_snapshot", strconv.FormatBool(old.PreDeploySnapshot), strconv.FormatBool(next.PreDeploySnapshot)},
		{"security_headers", strconv.FormatBool(old.SecurityHeaders), strconv.FormatBool(next.SecurityHeaders)},
	}
	var out []apitypes.SettingChange
	for _, f := range fields {
		if f.old != f.new {
			out = append(out, apitypes.SettingChange{Service: service, Field: f.name, Old: f.old, New: f.new})
		}
	}
	return out
}

func describeSettings(old, next apitypes.ServiceSettings) string {
	changes := settingChanges("", old, next)
	if len(changes) == 0 {
		return "no changes"
	}
	parts := make([]string, len(changes))
	for i, ch := range changes {
		parts[i] = fmt.Sprintf("%s %q → %q", ch.Field, ch.Old, ch.New)
	}
	return strings.Join(parts, ", ")
}
