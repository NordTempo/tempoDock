package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/builders"
	"github.com/NordTempo/tempoDock/internal/core/diagnosis"
	"github.com/NordTempo/tempoDock/internal/core/images"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/core/registryupkeep"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

const cleanupTimeout = time.Minute

var healthGrace = 5 * time.Second

type deployment struct {
	c    *Core
	ss   svcScope
	rel  store.Release
	rt   node.Runtime
	cfg  relconfig.Config
	log  *logWriter
	spec releaseSpec

	server store.Server

	old        *store.Release
	stateful   bool
	oldRemoved bool
	oldStopped bool
	// archives is whether its container archives WAL for point-in-time
	// restore (ADR 0093).
	archives bool
	// cancel is this deploy's registration with CancelRelease (ADR 0086).
	cancel *deployRun

	orphans []string
	// pre is how the pre-deploy command ran, for a diagnosis (ADR 0071);
	// nil when none ran.
	pre *apitypes.DiagnosisPreDeploy

	stalled *stalledPhase

	unhold func()
}

type stepError struct {
	code apitypes.ErrorCode
	err  error
}

func (e *stepError) Error() string { return e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

func step(code apitypes.ErrorCode, format string, args ...any) error {
	return &stepError{code: code, err: fmt.Errorf(format, args...)}
}

// deploy runs in its own goroutine with ctx, run's context (launch); the
// upload is removed when it finishes. A deploy canceled before its
// cutover (run, ADR 0086) ends as canceled instead of failed.
func (c *Core) deploy(ctx context.Context, run *deployRun, ss svcScope, rel store.Release, spec releaseSpec) {
	defer c.wg.Done()
	defer c.deploys.forget(rel.ID, run)
	// Before anything else: a running image scan is killed now, and none
	// starts until the platform is quiet again (ADR 0074).
	c.scans.Busy()
	defer c.scans.Done()
	if spec.upload != "" {
		defer func() { _ = os.Remove(spec.upload) }()
	}
	d := &deployment{c: c, ss: ss, rel: rel, rt: c.runtime(ss.env.ServerID), spec: spec, cancel: run}

	defer func() {
		if d.unhold != nil {
			d.unhold()
		}
	}()
	err := d.run(ctx)
	if by, canceled := run.finish(); canceled && err != nil {
		err = &canceledError{msg: "canceled by " + by}
	}
	if d.log != nil {
		d.log.Close()
	}
	if err != nil {
		d.fail(ctx, err)
	} else {
		c.afterActive(ctx, d.ss)
		if d.archives {
			c.pitr.Arrived(d.ss.svc.ID)
		}
		c.pitr.Active(ctx, d.ss.public(), d.spec.pitrOff, d.archives)
		c.backupSched.Kick()
	}
	if c.ctx.Err() == nil {
		c.endOldPasswords(context.WithoutCancel(ctx))

		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		if d.unhold == nil && c.leftToDeploy(fctx, d.ss) {
			d.unhold, _ = c.volumes.HoldStart(fctx, d.ss.svc.ID)
		}
		if d.unhold != nil {
			c.finishInterrupted(fctx, d.ss)
		}
		cancel()
	}
	if d.unhold != nil {
		d.unhold()
		d.unhold = nil
	}
	if spec.done != nil {
		spec.done(err == nil)
	}
	if p := spec.copied; p != nil {
		p.ok = err == nil
		_, p.canceled = errors.AsType[*canceledError](err)
		close(p.done)
	}
	c.gitDeployDone(ss, d.rel, err)
	c.previewReleaseDone(ss.envScope)
	c.touchSleep(ss.env.ID)
}

func (d *deployment) run(ctx context.Context) error {
	c := d.c
	var err error
	if p := d.spec.copied; p != nil && p.prev != nil {

		select {
		case <-p.prev.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if !p.prev.ok {
			if stop := p.prev.stopper(); stop.canceled {

				return &canceledError{msg: fmt.Sprintf("not deployed: %s was canceled first", stop.service)}
			}
			return step(apitypes.CodeDeployFailed, "not deployed: %s failed first", p.prev.stopper().service)
		}
	}
	if err := d.waitForMove(ctx); err != nil {
		return err
	}

	if d.ss.env.AsleepAt != nil || c.isAsleep(d.ss.env.ID) {
		d.event(ctx, "Waking environment "+d.ss.env.Name+" first")
		c.wakeFor(ctx, d.ss.envScope, "deploy")
		if env, err := c.store.GetEnvironment(ctx, d.ss.env.ID); err == nil {
			d.ss.env = env
		}
	}
	if d.server, err = c.store.GetServer(ctx, d.ss.env.ServerID); err != nil {
		return err
	}
	if d.cfg, err = c.openConfig(d.rel); err != nil {
		return err
	}
	if d.log, err = c.newBuildLog(d.ss, d.rel, newRedactor(d.cfg.Env)); err != nil {
		return err
	}

	if err := d.orphanCheck(ctx); err != nil {
		return err
	}

	d.setStatus(ctx, apitypes.ReleaseBuilding)
	imageID, err := d.image(ctx)
	if err != nil {
		return err
	}
	d.rel.ImageID = imageID
	if err := c.store.SetReleaseImage(ctx, store.SetReleaseImageParams{ImageRef: d.rel.ImageRef, ImageID: imageID, ID: d.rel.ID}); err != nil {
		return err
	}

	// starting: the pre-deploy command first (ADR 0045), then a new
	// container next to the old one, or instead of it for stateful
	// services.
	d.setStatus(ctx, apitypes.ReleaseStarting)
	network := d.ss.public().Network()
	if err := d.rt.EnsureNetwork(ctx, network, c.labels(d.ss, 0)); err != nil {
		return step(apitypes.CodeDeployFailed, "create network %s: %w", network, err)
	}
	if err := d.preDeploy(ctx); err != nil {
		return err
	}
	if old, err := c.store.GetActiveRelease(ctx, d.ss.svc.ID); err == nil {
		d.old = &old
	} else if !store.IsNotFound(err) {
		return err
	}
	d.stateful = len(d.cfg.Mounts) > 0
	if d.stateful {

		release, ok := c.volumes.HoldStart(ctx, d.ss.svc.ID)
		if !ok {
			return ctx.Err()
		}
		d.unhold = release
		if err := c.removeLeftovers(ctx, d.ss, d.rt, d.rel.ID); err != nil {
			return step(apitypes.CodeDeployFailed, "remove the leftover containers of %s: %w", d.ss, c.nodeErr(d.ss.env.ServerID, err))
		}
	}
	for _, m := range d.cfg.Mounts {
		if err := d.rt.EnsureVolume(ctx, m.DockerName, c.labels(d.ss, 0)); err != nil {
			return step(apitypes.CodeDeployFailed, "create volume %s: %w", m.Volume, err)
		}
	}
	if d.stateful && d.old != nil {
		d.event(ctx, fmt.Sprintf("Stopping release %d first: services with volumes are replaced, never run side by side", d.old.Number))
		d.oldRemoved = true
		if err := c.removeReleaseContainers(ctx, d.ss, d.old.ID, keepData); err != nil {
			return step(apitypes.CodeDeployFailed, "stop release %d: %w", d.old.Number, err)
		}
		d.oldStopped = true
	}
	ctr, err := d.startContainer(ctx)
	if err != nil {
		return err
	}
	if err := c.store.SetReleaseContainer(ctx, store.SetReleaseContainerParams{ContainerID: ctr.ID, ID: d.rel.ID}); err != nil {
		return err
	}
	d.rel.ContainerID = ctr.ID
	d.event(ctx, "Started container "+ctr.Name)
	if paths := ctr.AnonymousVolumes; len(paths) > 0 {
		// Each is a fresh anonymous volume, so whatever the service wrote
		// there is not in this container (ADR 0052).
		d.event(ctx, fmt.Sprintf("Warning: no volume covers %s, where the image keeps data: every new release starts with it empty, and only the last replaced container's copy is kept on the server. Add a volume at that path to keep the data", strings.Join(paths, ", ")))
	}

	d.setStatus(ctx, apitypes.ReleaseHealthChecking)
	hc := d.cfg.HealthCheck(healthGrace)
	if err := d.rt.HealthCheck(ctx, ctr, hc); err != nil {
		return step(apitypes.CodeHealthCheckFailed, "health check failed (%s, timeout %s): %w", d.cfg.HealthWhat(hc), hc.Timeout, err)
	}
	d.event(ctx, "Health check passed")
	return d.cutover(ctx)
}

const portTries = 3

func (d *deployment) startContainer(ctx context.Context) (node.Container, error) {
	c := d.c
	where := func() string { return c.serverName(ctx, d.ss.env.ServerID) }
	for try := 1; ; try++ {
		var ctr node.Container
		err := d.within(ctx, stalledPhase{what: "starting the container", limit: startWait, code: apitypes.CodeDeployFailed,
			hint: "the server's Docker didn't answer in time"}, func(ctx context.Context) error {
			spec := c.containerSpec(d.ss, d.rel, d.cfg)
			d.archives = pitr.Archives(spec, d.ss.svc.ID)
			var err error
			ctr, err = c.startContainer(ctx, d.rt, d.ss, spec)
			return err
		})
		switch {
		case err == nil:
			return ctr, nil
		case strings.Contains(err.Error(), "container name ") && strings.Contains(err.Error(), "already in use"):

			name := d.ss.public().Container(d.rel.Number)
			return ctr, step(apitypes.CodeDeployFailed, "start container: %w; no release owns that container, so Dock leaves it alone. A platform operator removes it on server %s with `docker rm -f %s`, then deploys again", err, where(), name)
		case d.rel.HostPort == 0 || !portInUse(err):
			return ctr, step(apitypes.CodeDeployFailed, "start container: %w", err)
		}
		port := d.rel.HostPort
		c.takenPort(d.ss.env.ServerID, port)
		if try == portTries {
			return ctr, step(apitypes.CodeDeployFailed, "start container: %w; port %d on server %s is held by something Dock doesn't track, as were the ports tried before it. A platform operator finds what with `sudo ss -ltnp 'sport = :%d'` on that server", err, port, where(), port)
		}
		if err := c.store.Tx(ctx, func(q *store.Queries) error {
			next, err := c.allocateHostPort(ctx, q, d.ss.env.ServerID)
			if err != nil {
				return err
			}
			d.rel.HostPort = next
			return q.MoveReleaseServing(ctx, store.MoveReleaseServingParams{HostPort: next, ContainerID: d.rel.ContainerID, ID: d.rel.ID})
		}); err != nil {
			return ctr, err
		}
		d.event(ctx, fmt.Sprintf("Port %d on server %s is held by something Dock doesn't track; starting on port %d instead", port, where(), d.rel.HostPort))
	}
}

func portInUse(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "address already in use") || strings.Contains(msg, "port is already allocated")
}

// waitForMove holds a deploy while its environment moves to another
// server (ADR 0063), so a deploy during server maintenance isn't
// refused: it goes on once the move ended, on the server the environment
// is on then, with a host port there. The environment is read again even
// when no move is open any more: one may have ended between the release
// being made and its deploy getting here. A deploy of a service that went
// to another project fails: it has the settings of the one it left.
func (d *deployment) waitForMove(ctx context.Context) error {
	c := d.c
	if hook := c.moves.deployHook; hook != nil {
		hook()
	}
	var stopped error
	if m, err := c.store.GetOpenEnvironmentMove(ctx, d.ss.env.ID); err == nil {
		if m.ToEnvironmentID == nil {
			d.event(ctx, "Waiting for server maintenance: the environment is moving to another server, and the deploy goes on once it is there")
		} else {
			d.event(ctx, "Waiting for a move of services out of the environment or into it; the deploy goes on once that is done")
		}
		_, stopped = c.waitForMove(ctx, d.ss.env.ID)
	} else if !store.IsNotFound(err) {
		return err
	}
	// Also for a deploy that was canceled while it waited: its end has to
	// know where the service is.
	ctx = context.WithoutCancel(ctx)
	svc, err := c.store.GetService(ctx, d.ss.svc.ID)
	if err != nil {
		return err
	}
	if stillIn(d.ss, svc) != nil {
		es, err := c.envByID(ctx, svc.EnvironmentID)
		if err != nil {
			return err
		}
		// Who sees it there hears of it, and what the switch took off the
		// release isn't staged again.
		d.ss = svcScope{es, svc}
		if d.rel, err = c.store.GetRelease(ctx, d.rel.ID); err != nil {
			return err
		}
		if stopped != nil {
			return stopped
		}
		return step(apitypes.CodeDeployFailed, "not deployed: %s moved to another project first; deploy it again", svc.Name)
	}
	if stopped != nil {
		return stopped
	}
	env, err := c.store.GetEnvironment(ctx, d.ss.env.ID)
	if err != nil || env.ServerID == d.ss.env.ServerID {
		return err
	}
	d.ss.env, d.rt = env, c.runtime(env.ServerID)
	if d.rel.HostPort == 0 {
		return nil
	}
	return c.store.Tx(ctx, func(q *store.Queries) error {
		port, err := c.allocateHostPort(ctx, q, env.ServerID)
		if err != nil {
			return err
		}
		d.rel.HostPort = port
		return q.MoveReleaseServing(ctx, store.MoveReleaseServingParams{HostPort: port, ContainerID: d.rel.ContainerID, ID: d.rel.ID})
	})
}

func (d *deployment) image(ctx context.Context) (string, error) {
	ref := d.rel.ImageRef
	switch apitypes.ReleaseSource(d.rel.Source) {
	case apitypes.SourceUpload:
		return d.build(ctx)
	case apitypes.SourceImage:
		d.event(ctx, "Pulling "+ref)
		id, err := d.pull(ctx, ref)
		if err != nil {
			return "", step(apitypes.CodeBuildFailed, "pull %s: %w", ref, err)
		}
		return id, nil
	default:
	}

	ok, err := d.rt.HasImage(ctx, ref)
	if err != nil {
		return "", err
	}
	from := ref
	if d.rel.ImageDigest != "" && d.c.reg != nil {
		if from = d.c.images.RegistryRef(ref, d.rel.ImageDigest); !ok && from != ref {
			if ok, err = d.rt.HasImage(ctx, from); err != nil {
				return "", err
			}
		}
	}
	if ok {
		return d.rel.ImageID, nil
	}
	if d.rel.ImageID != "" {
		d.event(ctx, fmt.Sprintf("Image %s is no longer on the server; pulling it", ref))
	} else {
		d.event(ctx, "Pulling "+from)
	}
	id, err := d.pull(ctx, from)
	if err != nil {
		return "", step(apitypes.CodeBuildFailed, "image %s is not on the server and could not be pulled: %w", from, err)
	}
	return id, nil
}

// pull pulls ref onto the release's server, with a pull token when it is
// in the platform registry: only for a repository of the release's own
// project (see pullAllowed). Any other registry gets the org's credential
// for its host, if there is one (ADR 0051).
//
// The pull has pullWait to finish (deploy_phases.go).
func (d *deployment) pull(ctx context.Context, ref string) (id string, err error) {
	err = d.within(ctx, stalledPhase{what: "pulling " + ref, limit: pullWait, code: apitypes.CodeBuildFailed,
		hint: "its registry or the server's connection may be slow"}, func(ctx context.Context) error {
		var err error
		id, err = d.pullNow(ctx, ref)
		return err
	})
	return id, err
}

func (d *deployment) pullNow(ctx context.Context, ref string) (string, error) {
	if repo, ok := d.c.images.InRegistry(ref); ok {
		if !d.c.images.PullAllowed(ctx, d.ss.project.ID, repo) {
			return "", fmt.Errorf("image %s belongs to another project; deploy it in that project, or push it to a registry of your own and deploy it with --image", ref)
		}
		release, err := d.registry(ctx)
		if err != nil {
			return "", err
		}
		defer release()
		return d.rt.Pull(ctx, ref, d.log, node.PullOptions{Token: d.c.reg.Token("server "+d.server.Name, repo, false)})
	}

	if _, ok := images.TagProject(ref); ok {
		return "", fmt.Errorf("image %s was built on a server and is no longer there, and without the platform registry there is no other copy; deploy the service again to build it", ref)
	}
	login, host, err := d.c.registryLogin(ctx, d.ss.project.OrgID, ref)
	if err != nil {
		return "", err
	}
	if login.Username == "" {
		id, err := d.rt.Pull(ctx, ref, d.log)
		if err != nil && host != "" && diagnosis.PullRefused(err.Error()) {
			err = fmt.Errorf("%w; if the image is private, an admin adds credentials for its registry with `dock registry login %s`", err, host)
		}
		return id, err
	}
	_, _ = fmt.Fprintf(d.log, "Signing in to %s as %s\n", host, login.Username)
	id, err := d.rt.Pull(ctx, ref, d.log, login)
	if err != nil && diagnosis.PullRefused(err.Error()) {
		err = fmt.Errorf("%w; check the credentials for %s, or replace them with `dock registry login %s`", err, host, host)
	}
	return id, err
}

func (d *deployment) build(ctx context.Context) (string, error) {
	c, ref := d.c, d.rel.ImageRef
	builder, brt, err := c.builders.Pick(ctx, d.server, d.ss.envScope.public())
	if err != nil {
		return "", step(apitypes.CodeBuildFailed, "%w", err)
	}
	f, err := os.Open(d.spec.upload)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	where := "this server"
	if builder.ID != d.server.ID {
		where = "the build server"
	}
	if c.reg != nil {

		release, err := d.registry(ctx)
		if err != nil {
			return "", err
		}
		defer release()
	}
	ticket, ahead := c.builders.Slots.Join(builder.ID, d.rel.ID, d.ss.project.OrgID)
	unlock := func() { c.builders.Slots.Leave(ticket) }
	defer unlock()
	if ahead > 0 {
		if ahead == 1 {
			d.event(ctx, "Waiting for another build on "+where+" to finish")
		} else {
			d.event(ctx, fmt.Sprintf("Waiting for %d other builds on %s to finish", ahead, where))
		}

		wait := stalledPhase{what: "waiting for other builds on " + where, limit: time.Duration(ahead) * builders.Timeout(builder), code: apitypes.CodeBuildFailed,
			hint: "the build before it didn't end"}
		if err := d.within(ctx, wait, func(ctx context.Context) error { return c.builders.Slots.Wait(ctx, ticket) }); err != nil {
			return "", err
		}
	}
	req := node.BuildRequest{
		Source: f, Dockerfile: d.ss.svc.DockerfilePath, BuildCommand: d.ss.svc.BuildCommand,
		StartCommand: d.cfg.Cmd, BuildArgs: d.cfg.Env, Tag: ref, Logs: d.log,
		CacheScope: d.c.cacheScope(d.ss.project.ID, d.ss.env.ID),
	}
	if rc := d.spec.repo; rc != nil {
		d.event(ctx, "Using settings from dock.toml")
		// The file wins over the service's build settings (ADR 0007).
		if rc.Build.Dockerfile != "" {
			req.Dockerfile, req.BuildCommand = rc.Build.Dockerfile, ""
		}
		if rc.Build.Command != "" {
			req.Dockerfile, req.BuildCommand = "", rc.Build.Command
		}
	}
	var repo string
	if c.reg != nil {
		repo = images.RepoOf(ref, c.reg.Host())
		req.Push = &node.PushTarget{Ref: c.reg.Host() + "/" + ref, Token: c.reg.Token("server "+builder.Name, repo, true)}
		defer c.reg.PushStarted()()
	}
	if builder.ID != d.server.ID {
		d.event(ctx, fmt.Sprintf("Building %s on %s", ref, where))
	} else {
		d.event(ctx, "Building "+ref)
	}
	timeout := builders.Timeout(builder)
	bctx, cancel := context.WithTimeout(ctx, timeout)
	built, err := brt.Build(bctx, req)
	cancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(bctx.Err(), context.DeadlineExceeded) {
			d.stalled = &stalledPhase{what: "the build (and its push)", limit: timeout, code: apitypes.CodeBuildFailed}
			return "", step(apitypes.CodeBuildFailed, "build took longer than %s and was stopped; raise [buildkit] timeout_minutes on the control plane if it needs longer", timeout)
		}
		if req.Push != nil {
			if why := registryupkeep.BucketTrouble(c.reg.Bucket()); why != "" {
				return "", step(apitypes.CodeBuildFailed, "build failed: %w (%s%s)", c.nodeErr(builder.ID, err), diagnosis.RegistryStorageSays, why)
			}
		}
		return "", step(apitypes.CodeBuildFailed, "build failed: %w", c.nodeErr(builder.ID, err))
	}
	d.event(ctx, "Built "+ref)
	id := built.ID
	if built.Base != "" {
		// What the image is built on, for the base image hint (ADR 0074).
		if err := c.store.SetReleaseBase(ctx, store.SetReleaseBaseParams{BaseImage: built.Base, BaseDigest: built.BaseDigest, ID: d.rel.ID}); err != nil {
			return "", err
		}
	}
	if req.Push == nil {
		return id, nil
	}
	unlock()
	digest, err := c.reg.Digest(ctx, repo, ref[strings.LastIndexByte(ref, ':')+1:])
	if err != nil {
		c.connectionFailed(ctx, "registry:push", "registry:push", "The platform registry is failing",
			fmt.Sprintf("A build pushed its image, but the registry couldn't find it: %v. Builds fail until the registry answers; see `dock registry`.", err), "dock registry")
		return "", step(apitypes.CodeBuildFailed, "find the pushed image in the registry: %w", err)
	}
	c.connectionWorks(ctx, "registry:push")
	d.rel.ImageDigest, d.rel.BuiltOnServerID = digest, &builder.ID
	if err := c.store.SetReleaseDigest(ctx, store.SetReleaseDigestParams{ImageDigest: digest, BuiltOnServerID: &builder.ID, ID: d.rel.ID}); err != nil {
		return "", err
	}
	if builder.ID == d.server.ID {
		return id, nil
	}
	from := c.images.RegistryRef(ref, digest)
	d.event(ctx, "Pulling "+from)
	if id, err = d.pull(ctx, from); err != nil {
		return "", step(apitypes.CodeBuildFailed, "pull %s: %w", from, err)
	}
	return id, nil
}

func (d *deployment) cutover(ctx context.Context) error {
	c := d.c
	if d.cancel != nil && !d.cancel.switching() {

		return context.Canceled
	}
	serverID := d.ss.env.ServerID
	canFallBack := d.old != nil && !d.oldRemoved

	ct, err := c.runtime(serverID).Inspect(ctx, d.rel.ContainerID)
	if err != nil {
		ct = node.Container{}
	}

	c.syncRepoJobs(ctx, d.ss, d.cfg)
	unlockRoutes := c.routeLocks.hold(serverID)
	routeErr := c.applyRoutesLocked(ctx, serverID, map[int64]routeOverride{d.ss.svc.ID: {port: d.rel.HostPort, release: d.rel.ID, headers: d.rel.SecurityHeaders}})
	if routeErr != nil && canFallBack {
		if err := c.applyRoutesLocked(ctx, serverID, nil); err != nil {
			c.log.Error("restore routes", "err", err)
		}
		unlockRoutes()
		return step(apitypes.CodeDeployFailed, "routes could not be updated: %w", routeErr)
	}

	prev := c.getStatus(d.ss.svc.ID)
	c.setStatus(d.ss, apitypes.ServiceStatus{State: apitypes.ServiceRunning, Health: apitypes.HealthState(ct.Health), StartedAt: startedAt(ct)})
	err = c.goLive(ctx, d.ss, func() error {
		return c.store.Tx(ctx, func(q *store.Queries) error {
			if d.old != nil {
				if err := q.SupersedeRelease(ctx, d.old.ID); err != nil {
					return err
				}
			}
			if d.ss.svc.StoppedAt != nil {
				// Any release that goes live runs the service again (ADR 0050).
				if err := q.ClearServiceStopped(ctx, d.ss.svc.ID); err != nil {
					return err
				}
			}
			return q.ActivateRelease(ctx, store.ActivateReleaseParams{FinishedAt: new(now()), ID: d.rel.ID})
		})
	})
	if err != nil {
		c.setStatus(d.ss, prev)

		if rerr := c.applyRoutesLocked(ctx, serverID, nil); rerr != nil {
			c.log.Error("restore routes", "err", rerr)
		}
		unlockRoutes()
		return err
	}
	unlockRoutes()
	d.ss.svc.StoppedAt, d.ss.svc.StoppedBy = nil, ""

	if routeErr != nil {

		c.routesWritten(serverID, routeErr)
		d.event(ctx, "Warning: routes could not be updated, Dock keeps trying: "+routeErr.Error())
	} else {
		d.event(ctx, fmt.Sprintf("Traffic switched to release %d", d.rel.Number))
	}
	c.adoptHealth(ctx, d.ss, d.rel.ContainerID)
	if d.old == nil {
		// Its first live release: verified domains get uptime checks
		// now that something answers them (ADR 0059), before the release
		// reads as live so whoever waits for it sees them.
		c.autoUptimeChecks(ctx, d.ss, "")
	}
	d.event(ctx, fmt.Sprintf("Release %d is live", d.rel.Number))
	d.publish(ctx)
	if d.old != nil {
		if old, err := c.store.GetRelease(ctx, d.old.ID); err == nil {
			c.publishRelease(ctx, d.ss, old)
		}
		if d.oldRemoved {
			c.freePort(ctx, d.old.ID)
		} else {

			select {
			case <-time.After(c.drain):
			case <-ctx.Done():
				return nil
			}
			d.event(ctx, fmt.Sprintf("Stopping release %d", d.old.Number))
			if err := c.retire(ctx, d.ss, d.old.ID); err != nil {
				d.event(ctx, fmt.Sprintf("Could not stop release %d (it keeps its port until it is removed): %v", d.old.Number, err))
			}
		}
	}

	c.images.RemoveOld(ctx, d.ss.public())
	c.regUpkeep.MaybePrune()
	return nil
}

// fail cleans up and marks the release failed. The old release keeps
// serving; for stateful services (already stopped) it is started again
// before the failure is recorded, so "failed" means "back to the previous
// state". A stopped service (ADR 0050) stays stopped.
//
// A canceled deploy (canceledError, ADR 0086) is cleaned up the same way
// but recorded with CodeDeployCanceled, without a diagnosis: nothing went
// wrong, so nothing alerts either.
//
// On shutdown it does nothing: the release stays in flight and recovery
// finishes it on the next start, so stopping the daemon never waits on
// containers (systemd gives it TimeoutStopSec=20).
func (d *deployment) fail(ctx context.Context, err error) {
	c := d.c
	if c.ctx.Err() != nil {
		c.log.Warn("deploy abandoned on shutdown; it fails on the next start", "service", d.ss.String(), "release", d.rel.Number)
		return
	}
	code, msg := apitypes.CodeInternal, err.Error()
	if se, ok := errors.AsType[*stepError](err); ok {
		code = se.code
	}
	_, canceled := errors.AsType[*canceledError](err)
	if canceled {
		code = apitypes.CodeDeployCanceled
	}
	serverID := d.ss.env.ServerID
	if !canceled && isOffline(err) && CodeOf(err) != apitypes.CodeServerOffline {

		if code == apitypes.CodeInternal {
			code = apitypes.CodeDeployFailed
		}
		msg = fmt.Sprintf("the server went offline during %s", d.rel.Status)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	c.errorIssues.Stopped(d.ss.svc.ID, d.rel.Number, now())

	var captured containerCapture
	if !canceled {
		captured = d.captureContainer(ctx)
	}
	if !c.keepsLogs(serverID) {

		c.saveContainerLogs(ctx, d.ss, d.rel.ID)
	}

	removeErr := c.removeReleaseContainers(ctx, d.ss, d.rel.ID, node.RemoveOptions{}, d.orphans...)
	if removeErr != nil {
		d.event(ctx, fmt.Sprintf("Could not remove the container of release %d: %v", d.rel.Number, c.nodeErr(serverID, removeErr)))
	}
	if d.spec.pitrOff {
		// Before the old release comes back: it decides whether that
		// container archives (ADR 0093).
		c.pitr.OffFailed(ctx, d.ss.public(), d.rel, d.oldStopped)
	}
	if d.spec.pitrOnFailed != nil {
		d.spec.pitrOnFailed(ctx, d.rel, d.oldStopped)
	}
	// A stopped service's old release had no container to bring back: it
	// stays stopped (ADR 0050).
	if d.oldRemoved && d.old != nil && d.ss.svc.StoppedAt == nil {
		later := isOffline(removeErr)
		switch {
		case removeErr == nil:
			later = isOffline(c.ensureRunning(ctx, d.ss, *d.old))
		case !later:

			d.event(ctx, fmt.Sprintf("Not starting release %d again while the new container may still be running; redeploy or roll back once it is gone", d.old.Number))
		}
		if later {

			c.ensureLater(ctx, d.ss.svc.ID)
			d.event(ctx, fmt.Sprintf("Release %d starts again when the server is back", d.old.Number))
		}
	}
	outcome := "failed (" + msg + ")"
	if canceled {
		outcome = "was " + msg
	} else {
		// Before the release reads as failed, so a failed release always
		// carries its cause (ADR 0071).
		d.recordDiagnosis(ctx, code, msg, isOffline(err), captured)
	}

	c.restage(ctx, d.ss, d.rel, outcome)
	c.markFailed(d.rel, code, msg)
	if removeErr == nil {
		c.freePort(ctx, d.rel.ID)
	}
	switch {
	case !canceled:
		d.event(ctx, fmt.Sprintf("Release %d failed: %s", d.rel.Number, msg))
	case d.old != nil && d.ss.svc.StoppedAt == nil:
		d.event(ctx, fmt.Sprintf("Release %d %s; release %d keeps serving", d.rel.Number, outcome, d.old.Number))
	default:
		d.event(ctx, fmt.Sprintf("Release %d %s", d.rel.Number, outcome))
	}
	d.publish(ctx)
}

const (
	failAttempts     = 6
	failRetryDelay   = 100 * time.Millisecond
	failWriteTimeout = 15 * time.Second
)

func (c *Core) markFailed(rel store.Release, code apitypes.ErrorCode, msg string) {
	p := store.FailReleaseParams{Error: msg, ErrorCode: string(code), FinishedAt: new(now()), ID: rel.ID}
	delay := failRetryDelay
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(c.ctx, failWriteTimeout)
		err := c.store.FailRelease(ctx, p)
		cancel()
		if err == nil || c.ctx.Err() != nil {
			return
		}
		c.log.Error("mark release failed", "release", rel.ID, "attempt", attempt, "err", err)
		if attempt == failAttempts {
			c.log.Error("release stays in flight until the daemon restarts; no deploy of its service starts before", "release", rel.ID)
			return
		}
		select {
		case <-time.After(delay):
		case <-c.ctx.Done():
			return
		}
		delay *= 2
	}
}

func (d *deployment) orphanCheck(ctx context.Context) error {
	ids, err := d.rt.ReleaseContainers(ctx, d.c.labels(d.ss, d.rel.ID))
	if err != nil {
		return step(apitypes.CodeDeployFailed, "list the containers of release %d: %w", d.rel.Number, d.c.nodeErr(d.ss.env.ServerID, err))
	}
	if len(ids) == 0 {
		return nil
	}
	d.orphans = ids
	short := make([]string, len(ids))
	for i, id := range ids {
		short[i] = id[:min(len(id), 12)]
	}
	return step(apitypes.CodeDeployFailed, "the server already runs containers labelled for release %d of %s that Dock doesn't manage, left from before the database was restored from an older backup. Nothing was changed; a platform operator has to remove them with `docker rm -f %s` on the server, then deploy again",
		d.rel.Number, d.ss, strings.Join(short, " "))
}

func (d *deployment) setStatus(ctx context.Context, s apitypes.ReleaseStatus) {
	if err := d.c.store.SetReleaseStatus(ctx, store.SetReleaseStatusParams{Status: string(s), ID: d.rel.ID}); err != nil {
		d.c.log.Error("set release status", "release", d.rel.ID, "err", err)
	}
	d.rel.Status = string(s)
	d.publish(ctx)
}

func (d *deployment) publish(ctx context.Context) {
	if r, err := d.c.store.GetRelease(ctx, d.rel.ID); err == nil {
		d.c.publishRelease(ctx, d.ss, r)
	}
}

func (d *deployment) event(ctx context.Context, msg string) { d.c.releaseEvent(ctx, d.ss, d.rel, msg) }

// startContainer starts a container of ss on rt from spec. Every release's
// container starts through it.
func (c *Core) startContainer(ctx context.Context, rt node.Runtime, ss svcScope, spec node.ContainerSpec) (node.Container, error) {
	if len(spec.Mounts) == 0 {
		return rt.Start(ctx, spec)
	}
	awaited, err := c.store.UseVolumes(ctx, ss.svc.ID)
	if err != nil {
		return node.Container{}, err
	}
	ctr, err := rt.Start(ctx, spec)
	if err == nil || len(awaited) == 0 {
		return ctr, err
	}
	// Without a container, nothing wrote the volumes.
	ctx = context.WithoutCancel(ctx)
	if left, lerr := rt.ServiceContainers(ctx, c.labels(ss, 0)); lerr == nil && len(left) == 0 {
		err = errors.Join(err, c.store.KeepSnapshot(ctx, store.KeepSnapshotParams{Awaited: true, ID: awaited[0]}))
	}
	return ctr, err
}

func (c *Core) restartRelease(ctx context.Context, ss svcScope, rel store.Release) error {
	cfg, err := c.openConfig(rel)
	if err != nil {
		return err
	}
	rt := c.runtime(ss.env.ServerID)
	if len(cfg.Mounts) > 0 {
		if err := c.removeLeftovers(ctx, ss, rt, rel.ID); err != nil {
			return fmt.Errorf("remove the leftover containers of %s: %w", ss, err)
		}
	}
	spec := c.containerSpec(ss, rel, cfg)
	ctr, err := c.startContainer(ctx, rt, ss, spec)
	if err != nil {
		return err
	}
	return c.nowRuns(ctx, ss, rel, spec, ctr.ID, apitypes.ServiceStatus{State: apitypes.ServiceRunning, StartedAt: startedAt(ctr)})
}

// errNotRecorded is a release's container that runs while the release
// doesn't say so. Its service stays marked to start again, which takes the
// container over.
var errNotRecorded = errors.New("its container runs, but could not be recorded")

// nowRuns takes over a container of rel that was started again, or found
// running: the release says so, and what follows its service hears of it.
func (c *Core) nowRuns(ctx context.Context, ss svcScope, rel store.Release, spec node.ContainerSpec, containerID string, status apitypes.ServiceStatus) error {
	if err := c.goLive(ctx, ss, func() error {
		return c.store.SetReleaseContainer(ctx, store.SetReleaseContainerParams{ContainerID: containerID, ID: rel.ID})
	}); err != nil {
		c.ensureLater(context.WithoutCancel(ctx), ss.svc.ID)
		return fmt.Errorf("%w: %w", errNotRecorded, err)
	}
	c.setStatus(ss, status)
	c.adoptHealth(ctx, ss, containerID)
	if ss.project.Kind == string(apitypes.ProjectDatabase) {
		c.shared.Replaced(ss.svc.ID)
	}
	if pitr.Archives(spec, ss.svc.ID) {
		c.pitr.Arrived(ss.svc.ID)
		c.pitr.Active(ctx, ss.public(), false, true)
	}
	return nil
}

func (c *Core) labels(ss svcScope, releaseID int64) node.Labels {
	return ss.public().Labels(c.install, releaseID)
}

func (c *Core) containerSpec(ss svcScope, rel store.Release, cfg relconfig.Config) node.ContainerSpec {
	image := rel.ImageRef
	if rel.ImageID != "" {

		image = rel.ImageID
	}
	spec := node.ContainerSpec{
		Name:    ss.public().Container(rel.Number),
		Image:   image,
		Labels:  c.labels(ss, rel.ID),
		Env:     cfg.Env,
		Network: ss.public().Network(),
		Aliases: cfg.Aliases,
		Resources: node.Resources{
			MemoryBytes: int64(cfg.MemoryMB) << 20,
			NanoCPUs:    int64(cfg.CPUs * 1e9),
		},
	}
	if args, ok := execForm(cfg.Cmd); ok {
		spec.Args = args
	} else {
		spec.Cmd = cfg.Cmd
	}
	if cfg.Published {
		spec.Port, spec.HostPort = cfg.Port, int(rel.HostPort)
	}
	for _, m := range cfg.Mounts {
		spec.Mounts = append(spec.Mounts, node.Mount{Volume: m.DockerName, Path: m.Path})
	}
	spec.Health = cfg.Liveness()
	c.addTracing(&spec, ss, rel)
	c.addArchiving(&spec, ss)
	return spec
}

// keepData removes the container of a release that went live: its
// anonymous volumes may hold the service's data (a Postgres image without
// a volume), so they are kept as the service's one kept copy (ADR 0052).
// Only a release that never went live is removed without it.
var keepData = node.RemoveOptions{KeepAnonymousVolumes: true}

// removeContainer stops (gracefully) and removes a container, with opts
// (keepData for a release that went live). Missing containers are fine.
// Until its destroy event arrives, the container's events are ignored
// (see onContainerEvent): stopping an active release's container
// (stateful recreate, archive) is not a crash or drift. Once stopped, its
// output is archived on its server (archiveLogs, ADR 0046). One removal of
// a container runs at a time: a second call waits for the first, and takes
// over if it failed.
func (c *Core) removeContainer(ctx context.Context, serverID int64, id string, opts node.RemoveOptions) error {
	finish, err := c.claimRemoval(ctx, id)
	if finish == nil {
		return err
	}
	removed := false
	defer func() { finish(removed) }()
	rt := c.runtime(serverID)
	if err := rt.Stop(ctx, id, stopTimeout); errors.Is(err, node.ErrNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("stop container %s: %w", id, err)
	}
	c.archiveLogs(ctx, serverID, rt, id)
	if err := rt.Remove(ctx, id, opts); err != nil && !errors.Is(err, node.ErrNotFound) {
		return fmt.Errorf("remove container %s: %w", id, err)
	}
	removed = true
	return nil
}

func (c *Core) claimRemoval(ctx context.Context, id string) (finish func(removed bool), err error) {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout+archiveTimeout+30*time.Second)
	defer cancel()
	var waited chan struct{}
	for {
		c.statusMu.Lock()
		running, ok := c.removing[id]
		if !ok {
			ours := make(chan struct{})
			c.removing[id] = ours
			c.statusMu.Unlock()
			return func(removed bool) {
				c.statusMu.Lock()
				if !removed && c.removing[id] == ours {
					delete(c.removing, id)
				}
				c.statusMu.Unlock()
				close(ours)
			}, nil
		}
		c.statusMu.Unlock()
		if running == waited {
			return nil, nil
		}
		select {
		case <-running:
			waited = running
		case <-ctx.Done():
			return nil, fmt.Errorf("container %s is still stopping; try again in a minute: %w", id, ctx.Err())
		}
	}
}

func (c *Core) isRemoving(id string) bool {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	_, ok := c.removing[id]
	return ok
}

func (c *Core) ownRemoval(ev node.ContainerEvent) bool {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	if _, ok := c.removing[ev.ContainerID]; !ok {
		return false
	}
	if ev.Action == "destroy" {
		delete(c.removing, ev.ContainerID)
	}
	return true
}

func (c *Core) removeContainers(ctx context.Context, serverID int64, ctrs []node.Container, opts node.RemoveOptions) error {
	var errs []error
	for _, ct := range ctrs {
		errs = append(errs, c.removeContainer(ctx, serverID, ct.ID, opts))
	}
	return errors.Join(errs...)
}

func (c *Core) removeReleaseContainers(ctx context.Context, ss svcScope, releaseID int64, opts node.RemoveOptions, keep ...string) error {
	serverID := ss.env.ServerID
	ids, err := c.runtime(serverID).ReleaseContainers(ctx, c.labels(ss, releaseID))
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if slices.Contains(keep, id) {
			continue
		}
		errs = append(errs, c.removeContainer(ctx, serverID, id, opts))
	}
	return errors.Join(errs...)
}

func (c *Core) removeLeftovers(ctx context.Context, ss svcScope, rt node.Runtime, keep int64) error {
	ctrs, err := rt.ServiceContainers(ctx, c.labels(ss, 0))
	if err != nil {
		return err
	}

	byRelease := map[int64][]node.Container{}
	for _, ct := range ctrs {
		id, err := strconv.ParseInt(ct.Labels.Release, 10, 64)
		if err != nil || id == keep {
			continue
		}
		byRelease[id] = append(byRelease[id], ct)
	}
	var errs []error
	for id, cs := range byRelease {
		rel, err := c.store.GetRelease(ctx, id)
		if store.IsNotFound(err) || (err == nil && rel.ServiceID != ss.svc.ID) {
			continue
		}
		if err != nil {
			return err
		}
		opts := keepData
		switch rel.Status {
		case string(apitypes.ReleaseFailed):
			opts = node.RemoveOptions{}
		case string(apitypes.ReleaseSuperseded):
		default:
			continue
		}
		c.releaseEvent(ctx, ss, rel, fmt.Sprintf("Removing leftover container of release %d (%s)", rel.Number, rel.Status))

		if err := c.removeContainers(ctx, ss.env.ServerID, cs, opts); err != nil {
			errs = append(errs, err)
			continue
		}
		c.freePort(ctx, rel.ID)
	}
	return errors.Join(errs...)
}

func (c *Core) retire(ctx context.Context, ss svcScope, releaseID int64) error {
	if err := c.removeReleaseContainers(ctx, ss, releaseID, keepData); err != nil {
		return err
	}
	c.freePort(ctx, releaseID)
	return nil
}

func (c *Core) freePort(ctx context.Context, releaseID int64) {
	if err := c.store.ClearReleaseHostPort(ctx, releaseID); err != nil {
		c.log.Error("free host port", "release", releaseID, "err", err)
	}
}

func (c *Core) buildLogPath(releaseID int64) string {
	return filepath.Join(c.cfg.DataDir, "builds", strconv.FormatInt(releaseID, 10)+".log")
}

func (c *Core) newBuildLog(ss svcScope, rel store.Release, red *redact.Redactor) (*logWriter, error) {
	f, err := os.OpenFile(c.buildLogPath(rel.ID), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &logWriter{f: f, emit: func(seq int, line string) {
		c.publishBuildLog(ss, red, apitypes.BuildLogLine{ReleaseNumber: rel.Number, Seq: seq, Text: line})
	}}, nil
}

const maxLogLine = 64 << 10

const maxBuildLog = 16 << 20

const logTruncated = "[build log truncated at %d MB; the rest of the output was dropped]"

type logWriter struct {
	mu   sync.Mutex
	f    *os.File
	buf  []byte
	out  []byte
	seq  int
	emit func(seq int, line string)

	limit   int64
	written int64
	full    bool
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if w.full {
		return n, nil
	}
	if w.written >= cmp.Or(w.limit, maxBuildLog) {
		w.truncate()
		return n, nil
	}
	w.out = w.out[:0]
	for len(p) > 0 {
		room := maxLogLine - len(w.buf)
		i := bytes.IndexByte(p, '\n')
		switch {
		case i >= 0 && i <= room:
			w.out = append(w.out, p[:i+1]...)
			w.buf = append(w.buf, p[:i]...)
			p = p[i+1:]
		case len(p) <= room && i < 0:
			w.out = append(w.out, p...)
			w.buf = append(w.buf, p...)
			p = nil
			continue
		default:
			w.out = append(append(w.out, p[:room]...), '\n')
			w.buf = append(w.buf, p[:room]...)
			p = p[room:]
		}
		w.emit(w.seq, string(w.buf))
		w.seq++
		w.buf = w.buf[:0]
	}
	_, err := w.f.Write(w.out)
	w.written += int64(len(w.out))
	if cap(w.out) > 4*maxLogLine {
		w.out = nil
	}
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (w *logWriter) truncate() {
	w.full = true
	if len(w.buf) > 0 {
		_, _ = w.f.Write([]byte("\n"))
		w.emit(w.seq, string(w.buf))
		w.seq++
		w.buf = nil
	}
	line := fmt.Sprintf(logTruncated, cmp.Or(w.limit, maxBuildLog)>>20)
	_, _ = w.f.Write([]byte(line + "\n"))
	w.emit(w.seq, line)
	w.seq++
}

// Close terminates a trailing partial line and closes the file.
func (w *logWriter) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		_, _ = w.f.Write([]byte("\n"))
		w.emit(w.seq, string(w.buf))
		w.buf = nil
	}
	_ = w.f.Close()
}

func (c *Core) cacheScope(projectID, envID int64) string {
	scope := fmt.Sprintf("p%d_e%d", projectID, envID)
	return fmt.Sprintf("%s_%x", scope, c.box.Tag("build cache scope", []byte(scope))[:8])
}
