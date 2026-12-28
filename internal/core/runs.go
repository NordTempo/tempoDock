package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/dbtemplates"
	"github.com/NordTempo/tempoDock/internal/core/diagnosis"
	"github.com/NordTempo/tempoDock/internal/core/jobrun"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// One-off commands in a service's active image (`dock run`, ADR 0048).
// A run is a job container (node.Containers.RunJob) with the active
// release's image, resolved variables and resource limits on the
// environment's private network, recorded in service_runs while it runs
// and audited as service.run when it ends.

const (
	// maxRunsPerService caps a service's concurrent one-off runs (`dock
	// run`), so a loop of runs can't take its server's memory. A job's
	// runs count against its own concurrency instead, and every run of
	// the service against apitypes.MaxJobConcurrency (ADR 0054).
	maxRunsPerService = 4

	keepRuns = 50

	runAuditCommand = 300

	runSnapshotNote = 100
)

var runSecond = time.Second

type runState struct {
	mu      sync.Mutex
	running map[int64]int
	oneOff  map[int64]int

	ended map[int64]chan struct{}
}

// Run is a command checked and recorded, ready to run once: Wait runs
// it, Abandon gives it up unrun. OpenRun makes one, and the job
// scheduler for a job's runs (job set).
type Run struct {
	c       *Core
	actor   Actor
	ss      svcScope
	rel     store.Release
	cfg     relconfig.Config
	row     store.ServiceRun
	job     *store.ServiceJob
	once    sync.Once
	release func()
}

type runSpec struct {
	command string
	timeout int
	volumes apitypes.RunVolumes
	tty     bool
	trigger apitypes.RunTrigger
	job     *store.ServiceJob

	noSnapshot bool
}

// OpenRun checks that the actor may run req's command in the service
// (scope deploy on its environment), checks the command, the volumes and
// the service's limit of concurrent runs, and records the run as running.
// A run mounting the volumes for writing first waits for a snapshot of
// them (ADR 0047) unless req.NoSnapshot; a failed snapshot refuses the
// run. tty marks a terminal session, whose output isn't kept.
func (c *Core) OpenRun(ctx context.Context, a Actor, ref ServiceRef, req apitypes.RunCommandRequest, tty bool) (*Run, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "running a command")
	if err != nil {
		return nil, err
	}
	cmd, err := checkCommand(req.Command)
	if err != nil {
		return nil, err
	}
	timeout, err := checkTimeout(req.TimeoutSeconds)
	if err != nil {
		return nil, err
	}
	return c.openRun(ctx, a, ss, runSpec{command: cmd, timeout: timeout, volumes: req.Volumes, tty: tty, trigger: apitypes.TriggerCommand, noSnapshot: req.NoSnapshot})
}

func checkCommand(cmd string) (string, error) {
	cmd = strings.TrimSpace(cmd)
	switch {
	case cmd == "":
		return "", invalid("give a command to run, e.g. `dock run -- ls`")
	case len(cmd) > apitypes.MaxCommandBytes:
		return "", invalid("the command is %d bytes; at most %d", len(cmd), apitypes.MaxCommandBytes)
	case !utf8.ValidString(cmd) || strings.ContainsRune(cmd, 0):
		return "", invalid("the command must be UTF-8 text without NUL bytes")
	}
	return cmd, nil
}

func checkTimeout(timeout int) (int, error) {
	switch {
	case timeout == 0:
		return apitypes.DefaultRunTimeoutSeconds, nil
	case timeout < 0 || timeout > apitypes.MaxRunTimeoutSeconds:
		return 0, invalid("timeout must be between 1 and %d seconds", apitypes.MaxRunTimeoutSeconds)
	}
	return timeout, nil
}

func (c *Core) openRun(ctx context.Context, a Actor, ss svcScope, spec runSpec) (*Run, error) {
	if ss.svc.ArchivedAt != nil {
		return nil, invalid("service %s is archived; restore it to run commands in it", ss.svc.Name)
	}

	c.wakeFor(ctx, ss.envScope, a.Name)
	rel, err := c.store.GetActiveRelease(ctx, ss.svc.ID)
	if store.IsNotFound(err) {
		return nil, conflict("%s has no active release to run the command in; deploy it first", ss.svc.Name)
	}
	if err != nil {
		return nil, err
	}
	cfg, err := c.openConfig(rel)
	if err != nil {
		return nil, err
	}
	volumes, err := runVolumes(ss, cfg, spec.volumes)
	if err != nil {
		return nil, err
	}
	endJob := func() {}
	if spec.job != nil {
		if endJob, err = c.holdJob(*spec.job); err != nil {
			return nil, err
		}
	}
	endRun, err := c.holdRun(ss, volumes, spec.job != nil)
	if err != nil {
		endJob()
		return nil, err
	}
	endAwake := c.holdAwake(ss.env.ID)
	release := func() { endRun(); endJob(); endAwake() }
	// A move waits for the runs it counts once it is in its hold: only a
	// counted run can tell that none is, and only then where the
	// environment is.
	if err = cmp.Or(c.moveHolds(ctx, ss, "run a command"), c.inPlace(ctx, ss.envScope, ss.svc.ID)); err == nil {
		ss.env, err = c.store.GetEnvironment(ctx, ss.env.ID)
	}
	if err != nil {
		release()
		return nil, err
	}
	var snapshot *int64
	if spec.job == nil && volumes == apitypes.VolumesWrite && !spec.noSnapshot {
		if snapshot, err = c.snapshotBeforeRun(ctx, a, ss, spec.command); err != nil {
			release()
			return nil, err
		}
	}
	params := store.InsertServiceRunParams{
		ServiceID: ss.svc.ID, ReleaseID: &rel.ID, Trigger: string(spec.trigger), Command: spec.command, Tty: spec.tty,
		Volumes: string(volumes), TimeoutSeconds: int64(spec.timeout), Actor: a.Name, ActorKind: a.Kind, StartedAt: now(),
		SnapshotID: snapshot,
	}
	if spec.job != nil {
		params.JobID = &spec.job.ID
	}
	if a.UserID != 0 {
		params.UserID = &a.UserID
	}
	if a.TokenID != 0 {
		params.TokenID = &a.TokenID
	}
	row, err := c.store.InsertServiceRun(ctx, params)
	if err != nil {
		release()
		return nil, err
	}
	ended := make(chan struct{})
	c.runs.mu.Lock()
	c.runs.ended[row.ID] = ended
	c.runs.mu.Unlock()
	hold := release
	release = func() {
		hold()
		c.runs.mu.Lock()
		if ch, ok := c.runs.ended[row.ID]; ok {
			close(ch)
			delete(c.runs.ended, row.ID)
		}
		c.runs.mu.Unlock()
	}
	r := &Run{c: c, actor: a, ss: ss, rel: rel, cfg: cfg, row: row, job: spec.job, release: release}
	c.publishRun(ss, rel, row, r.jobName())
	return r, nil
}

func (r *Run) jobName() string {
	if r.job == nil {
		return ""
	}
	return r.job.Name
}

func (c *Core) snapshotBeforeRun(ctx context.Context, a Actor, ss svcScope, cmd string) (*int64, error) {
	snap, err := c.SnapshotBefore(ctx, a, ss, apitypes.SnapshotBeforeRun, "before `dock run`: "+oneline.Clean(cmd, runSnapshotNote))
	if err != nil {
		code := CodeOf(err)
		if code == apitypes.CodeInternal {
			code = apitypes.CodeConflict
		}
		return nil, errf(code, "the snapshot of %s's volumes before the run failed, so the command didn't run: %v; fix that, or run it without a snapshot (--no-snapshot)", ss.svc.Name, err)
	}
	if snap == nil {
		return nil, nil
	}
	return &snap.ID, nil
}

func runVolumes(ss svcScope, cfg relconfig.Config, want apitypes.RunVolumes) (apitypes.RunVolumes, error) {
	_, database := dbtemplates.Of(ss.svc)
	switch {
	case want != "" && want != apitypes.VolumesNone && want != apitypes.VolumesRead && want != apitypes.VolumesWrite:
		return "", invalid("volumes must be none, read or write")
	case len(cfg.Mounts) == 0 || want == apitypes.VolumesNone:
		if want == apitypes.VolumesRead || want == apitypes.VolumesWrite {
			return "", invalid("%s has no volumes to mount", ss.svc.Name)
		}
		return apitypes.VolumesNone, nil
	case database:
		if want != "" {
			return "", invalid("%s is a database: commands run without its volume, which only its server may open; reach it over the network (its variables are set)", ss.svc.Name)
		}
		return apitypes.VolumesNone, nil
	case want == "":
		return apitypes.VolumesRead, nil
	}
	return want, nil
}

func (c *Core) holdRun(ss svcScope, volumes apitypes.RunVolumes, job bool) (func(), error) {
	id := ss.svc.ID
	c.runs.mu.Lock()
	defer c.runs.mu.Unlock()
	if !job && c.runs.oneOff[id] >= maxRunsPerService {
		return nil, conflict("%s already runs %d commands, the most at once; wait for one to end", ss.svc.Name, maxRunsPerService)
	}
	if c.runs.running[id] >= apitypes.MaxJobConcurrency {
		return nil, conflict("%s already runs %d commands and job runs, the most at once; wait for one to end", ss.svc.Name, apitypes.MaxJobConcurrency)
	}
	endWrite := func() {}
	if volumes == apitypes.VolumesWrite {
		var err error
		if endWrite, err = c.volumes.HoldRun(ss.public()); err != nil {
			return nil, err
		}
	}
	c.runs.running[id]++
	if !job {
		c.runs.oneOff[id]++
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			endWrite()
			c.runs.mu.Lock()
			defer c.runs.mu.Unlock()
			if c.runs.running[id]--; c.runs.running[id] <= 0 {
				delete(c.runs.running, id)
			}
			if job {
				return
			}
			if c.runs.oneOff[id]--; c.runs.oneOff[id] <= 0 {
				delete(c.runs.oneOff, id)
			}
		})
	}, nil
}

// Info is the run as it was recorded.
func (r *Run) Info() apitypes.CommandRun {
	out := r.c.toRun(r.ss, r.rel, r.row)
	out.Job = r.jobName()
	return out
}

// Abandon ends a run that never ran (the caller couldn't take its
// output) as canceled. It does nothing once Wait was called.
func (r *Run) Abandon() {
	r.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.c.ctx), cleanupTimeout)
		defer cancel()
		r.finish(ctx, apitypes.RunCanceled, nil, "it was canceled before it started", "")
	})
}

// Wait runs the command and blocks until it ended, returning how. stream
// (nil: none) connects it to its caller; without one, only the tail of
// its output is kept. The run ends at its timeout, when ctx ends
// (canceled) or when the control plane stops (interrupted). Only the
// first call runs it.
func (r *Run) Wait(ctx context.Context, stream *node.JobStream) apitypes.CommandRun {
	out := r.Info()
	r.once.Do(func() { out = r.wait(ctx, stream) })
	return out
}

func (r *Run) wait(ctx context.Context, stream *node.JobStream) apitypes.CommandRun {
	c := r.c
	timeout := time.Duration(r.row.TimeoutSeconds) * runSecond
	if stream != nil {

		var unwatch func()
		ctx, unwatch = c.watched(ctx, r.actor, 0, func(_ context.Context, now Actor) error {
			if err := now.requireScope(apitypes.ScopeDeploy, "running a command"); err != nil {
				return err
			}
			return now.checkEnv(apitypes.ScopeDeploy, "running a command", r.ss.project, r.ss.env)
		})
		defer unwatch()
	}
	jctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	if stream != nil && stream.Cut != nil {

		defer context.AfterFunc(jctx, stream.Cut)()
	}

	flush := func() error { return nil }
	red, err := c.logRedactor(ctx, r.actor, r.ss.envScope, r.rel)
	if red != nil && stream != nil {

		masked := *stream
		var flushOut, flushErr func() error
		masked.Stdout, flushOut = red.Writer(stream.Stdout)
		flushErr = func() error { return nil }
		if stream.Stderr != nil {
			masked.Stderr, flushErr = red.Writer(stream.Stderr)
		}
		stream, flush = &masked, func() error { return errors.Join(flushOut(), flushErr()) }
	}

	var res node.JobResult
	if err == nil {
		res, err = caught(c.log, "running a command", func() (node.JobResult, error) { return r.runJob(jctx, stream) })
	}
	if ferr := flush(); ferr != nil && err == nil {
		c.log.Debug("run: write held output", "run", r.row.ID, "err", ferr)
	}

	fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer fcancel()
	output := ""
	if !r.row.Tty {
		output = jobrun.Tail(res.Output)
	}
	switch {
	case err == nil && res.ExitCode == 0:
		return r.finish(fctx, apitypes.RunSucceeded, new(0), "", output)
	case err == nil:
		return r.finish(fctx, apitypes.RunFailed, new(res.ExitCode), "", output)
	case c.ctx.Err() != nil:
		return r.finish(fctx, apitypes.RunInterrupted, nil, "the control plane stopped while it ran; run it again", output)
	case ctx.Err() != nil:
		return r.finish(fctx, apitypes.RunCanceled, nil, "its caller went away, so it was stopped", output)
	case errors.Is(jctx.Err(), context.DeadlineExceeded):
		return r.finish(fctx, apitypes.RunTimedOut, nil, fmt.Sprintf("it ran longer than its %s timeout and was stopped", timeout), output)
	}
	return r.finish(fctx, apitypes.RunFailed, nil, "it could not run: "+c.nodeErr(r.ss.env.ServerID, err).Error(), output)
}

func (r *Run) runJob(ctx context.Context, stream *node.JobStream) (node.JobResult, error) {
	c, ss := r.c, r.ss
	rt, err := c.runtimeFor(ss.env.ServerID)
	if err != nil {
		return node.JobResult{}, err
	}
	network := ss.public().Network()
	if err := rt.EnsureNetwork(ctx, network, c.labels(ss, 0)); err != nil {
		return node.JobResult{}, err
	}
	spec := c.releaseJob(ss, r.rel, r.cfg, ss.public().DockerName(fmt.Sprintf("run%d", r.row.ID)), r.row.Command)
	if err := c.jobrun.EnsureImage(ctx, ss.env.ServerID, rt, spec.Image); err != nil {
		return node.JobResult{}, err
	}
	if stream == nil {

		stream = &node.JobStream{}
	}
	spec.Stream = stream
	if v := apitypes.RunVolumes(r.row.Volumes); v != apitypes.VolumesNone {
		for _, m := range r.cfg.Mounts {
			spec.Mounts = append(spec.Mounts, node.Mount{Volume: m.DockerName, Path: m.Path, ReadOnly: v == apitypes.VolumesRead})
		}
		if v == apitypes.VolumesWrite {
			if _, err := c.store.UseVolumes(ctx, ss.svc.ID); err != nil {
				return node.JobResult{}, err
			}
		}
	}
	return rt.RunJob(ctx, spec)
}

func (r *Run) finish(ctx context.Context, status apitypes.RunStatus, exit *int, msg, output string) apitypes.CommandRun {
	c := r.c
	defer r.release()
	at := now()
	var code *int64
	if exit != nil {
		code = new(int64(*exit))
	}
	cause := ""
	if status == apitypes.RunFailed && exit != nil && !r.row.Tty {
		// Why, by the deploy diagnosis's rules (ADR 0071); a terminal
		// session keeps no output to judge.
		// Everyone who reads the service sees it (ListRuns), so it is
		// masked for all, like a log line.
		cause, _ = newRedactor(r.cfg.Env).Line(diagnosis.RunCause(r.row.Command, r.cfg, *exit, output))
	}
	if err := c.store.FinishServiceRun(ctx, store.FinishServiceRunParams{
		Status: string(status), ExitCode: code, Error: msg, Output: output, Cause: cause, FinishedAt: &at, ID: r.row.ID,
	}); err != nil {
		c.log.Error("record the end of a run", "run", r.row.ID, "err", err)
	}
	r.row.Status, r.row.ExitCode, r.row.Error, r.row.Output, r.row.Cause, r.row.FinishedAt = string(status), code, msg, output, cause, &at
	c.endOldPasswords(ctx)

	r.release()
	if r.job != nil {

		c.trimJobRuns(ctx, r.job.ID)
		c.publishRun(r.ss, r.rel, r.row, r.job.Name)
		c.jobEnded(r.ss, *r.job, r.row)
	} else {
		if err := c.store.TrimServiceRuns(ctx, store.TrimServiceRunsParams{ServiceID: r.ss.svc.ID, Keep: keepRuns}); err != nil {
			c.log.Error("trim run history", "service", r.ss.String(), "err", err)
		}
		c.audit(ctx, r.actor, "service.run", &r.ss.project, &r.ss.env, r.ss.String(), runSummary(r.row, c.shownCommand(r.rel, r.row.Command, runAuditCommand)))
		c.publishRun(r.ss, r.rel, r.row, "")
	}
	out := c.toRun(r.ss, r.rel, r.row)
	out.Job = r.jobName()
	c.maskRunOutput(ctx, r.actor, r.ss.envScope, r.rel, &out)
	return out
}

func (c *Core) maskRunOutput(ctx context.Context, a Actor, es envScope, rel store.Release, run *apitypes.CommandRun) {
	if run.Output == "" {
		return
	}
	red, err := c.logRedactor(ctx, a, es, rel)
	if err != nil {
		c.log.Error("mask a run's output", "run", run.ID, "err", err)
		run.Output = ""
		return
	}
	run.Output, _ = red.Line(run.Output)
}

func runSummary(row store.ServiceRun, command string) string {
	took := ""
	if row.FinishedAt != nil {
		took = " after " + row.FinishedAt.Sub(row.StartedAt).Round(time.Second).String()
	}
	end := ""
	switch apitypes.RunStatus(row.Status) {
	case apitypes.RunSucceeded, apitypes.RunFailed:
		if row.ExitCode != nil {
			end = fmt.Sprintf("exit code %d%s", *row.ExitCode, took)
			break
		}
		end = row.Error
	default:
		end = strings.ReplaceAll(row.Status, "_", " ") + took
	}
	kind := "ran"
	if row.Tty {
		kind = "ran a terminal session:"
	}
	return fmt.Sprintf("%s `%s`: %s", kind, command, end)
}

// tail keeps the end of what a job prints.
type tail struct {
	mu  sync.Mutex
	b   []byte
	cut bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - 4096; over > 0 {
		t.b, t.cut = append(t.b[:0], t.b[over:]...), true
	}
	return len(p), nil
}

// String is the last lines printed. A first line that lost its start is left
// out: masking wouldn't know what is left of a secret in it.
func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, rest, ok := strings.Cut(string(t.b), "\n"); ok && t.cut {
		return rest
	}
	return string(t.b)
}

// StartRun opens a run and runs it in the background, without a stream
// (the UI's and API's runs): the answer is the run, running; a run
// event says when it ended.
func (c *Core) StartRun(ctx context.Context, a Actor, ref ServiceRef, req apitypes.RunCommandRequest) (apitypes.CommandRun, error) {
	r, err := c.OpenRun(ctx, a, ref, req, false)
	if err != nil {
		return apitypes.CommandRun{}, err
	}
	info := r.Info()
	c.goCounted("running a command", func() { r.Wait(c.ctx, nil) })
	return info, nil
}

// RunCommand opens a run and blocks until it ended, without a stream
// (agents' run_command): ctx ending cancels it.
func (c *Core) RunCommand(ctx context.Context, a Actor, ref ServiceRef, req apitypes.RunCommandRequest) (apitypes.CommandRun, error) {
	r, err := c.OpenRun(ctx, a, ref, req, false)
	if err != nil {
		return apitypes.CommandRun{}, err
	}
	return r.Wait(ctx, nil), nil
}

// WaitRun waits until one of a service's runs ended, at most wait, and
// returns it as GetRun does (scope deploy): ended, or still running when
// the wait is over. Nothing polls: the run closes its channel as it ends.
func (c *Core) WaitRun(ctx context.Context, a Actor, ref ServiceRef, id int64, wait time.Duration) (apitypes.CommandRun, error) {
	if _, err := c.GetRun(ctx, a, ref, id); err != nil {
		return apitypes.CommandRun{}, err
	}
	c.runs.mu.Lock()
	ended, running := c.runs.ended[id]
	c.runs.mu.Unlock()
	if running {
		t := time.NewTimer(wait)
		select {
		case <-ended:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
	}
	return c.GetRun(ctx, a, ref, id)
}

// ListRuns returns a service's latest runs, newest first, without their
// output. Scope read.
func (c *Core) ListRuns(ctx context.Context, a Actor, ref ServiceRef) ([]apitypes.CommandRun, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeRead, "listing a service's runs")
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListServiceRuns(ctx, store.ListServiceRunsParams{ServiceID: ss.svc.ID, Limit: keepRuns})
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.CommandRun, 0, len(rows))
	for _, row := range rows {
		out = append(out, c.toRun(ss, store.Release{Number: row.ReleaseNumber}, store.ServiceRun{
			ID: row.ID, ServiceID: row.ServiceID, ReleaseID: row.ReleaseID, Trigger: row.Trigger, Command: row.Command, Tty: row.Tty,
			Volumes: row.Volumes, TimeoutSeconds: row.TimeoutSeconds, Status: row.Status, ExitCode: row.ExitCode, Error: row.Error, Cause: row.Cause,
			Actor: row.Actor, ActorKind: row.ActorKind, StartedAt: row.StartedAt, FinishedAt: row.FinishedAt, SnapshotID: row.SnapshotID,
		}))
	}
	return out, nil
}

// GetRun returns one of a service's runs with its output's tail. Its
// output is whatever the command printed, which can be its variables, so
// it takes the scope running one does (deploy), and secret values are
// masked for callers who can't reveal them (maskRunOutput).
func (c *Core) GetRun(ctx context.Context, a Actor, ref ServiceRef, id int64) (apitypes.CommandRun, error) {
	ss, err := c.serviceFor(ctx, a, ref, apitypes.ScopeDeploy, "reading a run's output")
	if err != nil {
		return apitypes.CommandRun{}, err
	}
	row, err := c.store.GetServiceRun(ctx, store.GetServiceRunParams{ID: id, ServiceID: ss.svc.ID})
	if store.IsNotFound(err) {
		return apitypes.CommandRun{}, notFound("run %d of %s not found; see `dock runs`", id, ss.svc.Name)
	}
	if err != nil {
		return apitypes.CommandRun{}, err
	}
	rel, err := c.runRelease(ctx, row)
	if err != nil {
		return apitypes.CommandRun{}, err
	}
	out := c.toRun(ss, rel, row)
	if row.JobID != nil {
		if job, err := c.store.GetServiceJobByID(ctx, *row.JobID); err == nil {
			out.Job = job.Name
		}
	}
	c.maskRunOutput(ctx, a, ss.envScope, rel, &out)
	return out, nil
}

func (c *Core) runRelease(ctx context.Context, row store.ServiceRun) (store.Release, error) {
	if row.ReleaseID == nil {
		return store.Release{}, nil
	}
	return c.store.GetRelease(ctx, *row.ReleaseID)
}

func (c *Core) toRun(ss svcScope, rel store.Release, row store.ServiceRun) apitypes.CommandRun {
	out := apitypes.CommandRun{
		ID: row.ID, Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
		Trigger: apitypes.RunTrigger(row.Trigger), Command: row.Command, Release: rel.Number, TTY: row.Tty,
		Volumes: apitypes.RunVolumes(row.Volumes), TimeoutSeconds: int(row.TimeoutSeconds), Status: apitypes.RunStatus(row.Status),
		Error: row.Error, Cause: row.Cause, Output: row.Output, CreatedBy: row.Actor, StartedAt: row.StartedAt, FinishedAt: row.FinishedAt,
		Snapshot: deref(row.SnapshotID),
	}
	if row.ExitCode != nil {
		out.ExitCode = new(int(*row.ExitCode))
	}
	return out
}

func (c *Core) publishRun(ss svcScope, rel store.Release, row store.ServiceRun, job string) {
	run := c.toRun(ss, rel, row)
	run.Output, run.Job = "", job
	c.publish(ss, apitypes.Event{Type: apitypes.EventRun, Run: &run})
}

func (c *Core) interruptRuns(ctx context.Context) error {
	rows, err := c.store.ListRunningServiceRuns(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		ss, err := c.scopeOf(ctx, row.ServiceID)
		if err != nil {
			return err
		}
		rel, err := c.runRelease(ctx, row)
		if err != nil {
			return err
		}
		a := Actor{Kind: row.ActorKind, Name: row.Actor, OrgID: ss.project.OrgID}
		if row.UserID != nil {
			a.UserID = *row.UserID
		}
		if row.TokenID != nil {
			a.TokenID = *row.TokenID
		}
		r := &Run{c: c, actor: a, ss: ss, rel: rel, row: row, release: func() {}}
		if row.JobID != nil {
			job, err := c.store.GetServiceJobByID(ctx, *row.JobID)
			if err != nil {
				return err
			}
			r.job = &job
		}
		r.finish(ctx, apitypes.RunInterrupted, nil, "the control plane restarted while it ran; run it again", "")
	}
	return nil
}
