package updates

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/update"
	"github.com/NordTempo/tempoDock/internal/version"
)

// Start updates Dock to target (the newest release when empty) for by:
// the control plane first, through the root updater, then every node
// behind it. It calls started with the audit summary once the update is
// under way, before it runs, and answers as Status does; the update event
// follows it, and platform.updated or platform.update_failed ends it.
func (s *Service) Start(ctx context.Context, by, target string, started func(summary string)) (apitypes.UpdateStatus, error) {
	if !update.IsRelease(version.Version) {
		return apitypes.UpdateStatus{}, invalid("this control plane runs a development build (%s), not a release; update it by hand with install.sh", version.Version)
	}
	if target == "" {
		s.checkReleases(ctx, false)
		st, err := s.status(ctx, false)
		if err != nil {
			return st, err
		}
		if st.Latest == "" && st.CheckError != "" {
			return st, invalid("no release to update to. %s", st.CheckError)
		}
		if st.Latest == "" {
			return st, invalid("no release to update to: the source lists none")
		}
		target = st.Latest
	}
	if !update.IsRelease(target) {
		return apitypes.UpdateStatus{}, invalid("%q is not a release version like v1.2.3", target)
	}
	if update.Newer(version.Version, target) {
		return apitypes.UpdateStatus{}, invalid("this control plane runs %s, newer than %s; updates only go forward (migrations can't be undone)", version.Version, target)
	}
	self := target != version.Version
	if !self {
		st, err := s.status(ctx, false)
		if err != nil || !slices.ContainsFunc(st.Servers, func(s apitypes.UpdateServer) bool { return s.Behind }) {
			return st, err
		}
	}
	if self && !fileExists(s.d.PathUnit) {
		return apitypes.UpdateStatus{}, invalid("this control plane has no updater (dock-update.path): update it by hand once with install.sh from the new release, and the next update can run from here")
	}
	dir := update.Dir(s.d.DataDir)
	s.mu.Lock()
	if s.running != nil || update.Exists(dir, update.RequestFile) || update.Exists(dir, update.ApplyingFile) {
		s.mu.Unlock()
		return apitypes.UpdateStatus{}, datapanel.Errorf(apitypes.CodeConflict, "an update is already running; wait for it to finish")
	}
	stage := apitypes.UpdateDownloading
	if !self {
		stage = apitypes.UpdateServers
	}
	s.running = &apitypes.UpdateRun{Version: target, Stage: stage, RequestedBy: by, StartedAt: now()}
	clear(s.nodes)
	s.mu.Unlock()
	if self {
		started(fmt.Sprintf("started updating dock from %s to %s", version.Version, target))
	} else {
		started(fmt.Sprintf("started updating the servers behind to %s", target))
	}
	s.d.Go("updating Dock", func() {
		r := update.Request{Version: target, RequestedBy: by, RequestedAt: now(), Servers: true}
		if self {
			s.updateControlPlane(r)
		} else {
			s.updateNodes(r)
		}
	})
	st, err := s.status(ctx, false)
	s.publish(st)
	return st, err
}

func (s *Service) updateControlPlane(r update.Request) {
	ctx, cancel := context.WithTimeout(s.d.Ctx, stageTimeout)
	defer cancel()
	if _, err := s.stage(ctx, r.Version); err != nil {
		s.end(fmt.Errorf("download %s: %w", r.Version, err), r)
		return
	}

	s.mu.Lock()
	if s.running != nil {
		s.running.Stage = apitypes.UpdateApplying
	}
	s.holdSince = now()
	var drained chan struct{}
	if s.changes > 0 {
		s.drained = make(chan struct{})
		drained = s.drained
	}
	s.mu.Unlock()
	s.publishStatus()
	if drained != nil {
		select {
		case <-s.d.Ctx.Done():
			return
		case <-drained:
		case <-time.After(s.d.DrainWait):
			s.end(fmt.Errorf("changes started before the update were still running after %s; try again once they are done", s.d.DrainWait), r)
			return
		}
	}
	dir := update.Dir(s.d.DataDir)
	if err := update.WriteJSON(dir, update.RequestFile, r, nil); err != nil {
		s.end(fmt.Errorf("ask the updater: %w", err), r)
		return
	}
	s.d.Log.Info("update staged; the updater takes over", "version", r.Version)

	select {
	case <-s.d.Ctx.Done():
		return
	case <-time.After(pickupTimeout):
	}

	withdrawn := filepath.Join(dir, ".withdrawn-"+update.RequestFile)
	if err := os.Rename(filepath.Join(dir, update.RequestFile), withdrawn); err != nil {
		return
	}
	_ = os.Remove(withdrawn)
	s.end(errors.New("the updater didn't start; check it is installed and enabled: sudo systemctl enable --now dock-update.path"), r)
}

func (s *Service) stage(ctx context.Context, v string) (update.Sums, error) {
	archs := []string{runtime.GOARCH}
	if nodes := s.d.Host.Nodes(); nodes != nil {
		servers, err := s.d.Store.ListServers(ctx)
		if err != nil {
			return nil, err
		}
		for _, srv := range servers {
			if h := nodes.State(srv.ID).Hello; !srv.Local && h.Arch != "" && !slices.Contains(archs, h.Arch) {
				archs = append(archs, h.Arch)
			}
		}
	}
	return update.Stage(ctx, s.d.Source, s.d.DataDir, v, archs...)
}

// Finished takes the updater's result: it audits it, keeps it for the
// status, and goes on with the nodes when the control plane updated. The
// updater calls it (POST /internal/update) and the daemon's start runs
// it, for a result written while the daemon wasn't listening. Running it
// twice does nothing the second time.
func (s *Service) Finished(ctx context.Context) {
	dir := update.Dir(s.d.DataDir)
	s.mu.Lock()
	var res update.Result
	err := update.ReadJSON(dir, update.ResultFile, &res)
	if err == nil {
		err = os.Rename(filepath.Join(dir, update.ResultFile), filepath.Join(dir, update.LastResultFile))
	}
	if err != nil {
		s.mu.Unlock()
		if !errors.Is(err, fs.ErrNotExist) {
			s.d.Log.Error("read the update result", "err", err)
		}
		return
	}
	s.last, s.running = &res, nil
	s.mu.Unlock()
	took := res.FinishedAt.Sub(res.StartedAt).Round(time.Second)
	switch res.Status {
	case update.Succeeded:
		s.d.Host.Audit(ctx, "platform.updated", "dock",
			fmt.Sprintf("updated dock from %s to %s in %s (asked by %s); backup %s", res.From, res.Version, took, res.RequestedBy, res.Backup))
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: updateAlertKey, Resolve: true})
	default:
		how := strings.ReplaceAll(string(res.Status), "_", " ")
		s.d.Host.Audit(ctx, "platform.update_failed", "dock",
			fmt.Sprintf("updating dock from %s to %s %s after %s: %s", res.From, res.Version, how, took, res.Error))
		s.d.Alerts.Signal(ctx, updateFailed(fmt.Sprintf("Updating the control plane from %s to %s %s: %s.", res.From, res.Version, how, strings.TrimRight(res.Error, ". "))))
	}
	if res.Status == update.Succeeded && res.Servers && res.Version == version.Version {
		s.mu.Lock()
		s.running = &apitypes.UpdateRun{Version: res.Version, Stage: apitypes.UpdateServers, RequestedBy: res.RequestedBy, StartedAt: res.StartedAt}
		s.mu.Unlock()
		s.d.Go("updating the servers", func() { s.updateNodes(res.Request) })
	}
	if st, err := s.status(ctx, false); err == nil {
		s.publish(st)
	}
}

// LoadLast reads the last finished update for the status.
func (s *Service) LoadLast() {
	var res update.Result
	if update.ReadJSON(update.Dir(s.d.DataDir), update.LastResultFile, &res) == nil {
		s.mu.Lock()
		s.last = &res
		s.mu.Unlock()
	}
}

func (s *Service) updateNodes(r update.Request) {
	defer s.end(nil, r)
	nodes := s.d.Host.Nodes()
	if nodes == nil {
		return
	}
	ctx := s.d.Ctx
	servers, err := s.d.Store.ListServers(ctx)
	if err != nil {
		s.d.Log.Error("update nodes", "err", err)
		return
	}
	var sums update.Sums
	for _, srv := range servers {
		if srv.Local || srv.RevokedAt != nil {
			continue
		}
		state := nodes.State(srv.ID)
		hello := state.Hello
		if hello.Version == r.Version {
			continue
		}
		if state.Status == remote.StatusIncompatible {
			s.setNode(srv.ID, nodeSkipped, "runs "+hello.Version+", too old for this control plane: "+manualUpdate(r.Version))
			continue
		}
		s.setNode(srv.ID, nodeUpdating, "")
		wait, cancel := context.WithTimeout(ctx, nodeOnlineWait)
		err := nodes.WaitOnline(wait, srv.ID)
		cancel()
		if err != nil {
			s.setNode(srv.ID, nodeSkipped, "offline; the next update takes it")
			continue
		}
		if hello = nodes.State(srv.ID).Hello; hello.Version == r.Version {
			s.setNode(srv.ID, nodeUpdated, "")
			continue
		}
		if hello.Protocol < remote.UpdateProtocol || hello.Arch == "" {
			s.setNode(srv.ID, nodeSkipped, "runs "+hello.Version+", which can't update over its link: "+manualUpdate(r.Version))
			continue
		}
		if sums == nil {
			stageCtx, cancel := context.WithTimeout(ctx, stageTimeout)
			sums, err = s.stage(stageCtx, r.Version)
			cancel()
			if err != nil {
				s.setNode(srv.ID, nodeFailed, "download "+r.Version+": "+err.Error())
				s.d.Host.Audit(ctx, "server.update_failed", "server "+srv.Name, fmt.Sprintf("updating server %s to %s failed: %v", srv.Name, r.Version, err))
				s.nodeAlert(ctx, srv, r.Version, "download: "+err.Error())
				return
			}
		}
		s.Applying(srv.ID, now().Add(nodeUpdateTimeout))
		uctx, cancel := context.WithTimeout(ctx, nodeUpdateTimeout)
		_, err = nodes.UpdateNode(uctx, srv.ID, remote.NodeUpdate{
			Version: r.Version, RequestedBy: r.RequestedBy, Dir: update.ReleaseDir(s.d.DataDir, r.Version), Sums: sums,
		})
		cancel()
		if err != nil {
			s.setNode(srv.ID, nodeFailed, err.Error())
			s.d.Host.Audit(ctx, "server.update_failed", "server "+srv.Name, fmt.Sprintf("updating server %s from %s to %s failed: %v", srv.Name, hello.Version, r.Version, err))
			s.nodeAlert(ctx, srv, r.Version, err.Error())
			continue
		}
		s.setNode(srv.ID, nodeUpdated, "")
		s.nodeAlert(ctx, srv, r.Version, "")
		s.d.Host.Audit(ctx, "server.updated", "server "+srv.Name, fmt.Sprintf("updated server %s from %s to %s", srv.Name, hello.Version, r.Version))
	}
}

func (s *Service) end(err error, r update.Request) {
	s.mu.Lock()
	s.running = nil
	if err != nil {
		s.last = &update.Result{Request: r, From: version.Version, Status: update.Failed, Error: err.Error(), StartedAt: r.RequestedAt, FinishedAt: now()}
	}
	s.mu.Unlock()
	if err != nil {
		s.d.Log.Error("update failed", "version", r.Version, "err", err)
		s.d.Host.Audit(s.d.Ctx, "platform.update_failed", "dock", fmt.Sprintf("updating dock from %s to %s failed: %v", version.Version, r.Version, err))
		s.d.Alerts.Signal(s.d.Ctx, updateFailed(fmt.Sprintf("Updating the control plane from %s to %s failed before it changed anything: %v.", version.Version, r.Version, err)))
	}
	s.publishStatus()
}

const updateAlertKey = "update:dock"

func updateFailed(msg string) alerts.Signal {
	return alerts.Signal{
		Key: updateAlertKey, Kind: apitypes.AlertUpdateFailed, Severity: apitypes.SeverityWarning,
		Title: "Dock update failed", Message: msg + " Dock keeps running the version it had.", Command: "dock update",
	}
}

func (s *Service) nodeAlert(ctx context.Context, srv store.Server, version, msg string) {
	key := "update:" + strconv.FormatInt(srv.ID, 10)
	if msg == "" {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: key, Resolve: true})
		return
	}
	s.d.Alerts.Signal(ctx, alerts.Signal{
		Key: key, Kind: apitypes.AlertUpdateFailed, Severity: apitypes.SeverityWarning, Server: srv.Name,
		Title:   "Dock update failed on " + srv.Name,
		Message: fmt.Sprintf("Updating server %s to %s failed: %s. It keeps running its version; the next update tries again.", srv.Name, version, strings.TrimRight(msg, ". ")),
		Command: "dock update",
	})
}

func (s *Service) setNode(id int64, state, msg string) {
	s.mu.Lock()
	was := s.nodes[id].until
	s.nodes[id] = nodeUpdate{state: state, err: msg}
	s.mu.Unlock()
	s.publishStatus()
	if !was.IsZero() {
		s.d.Host.ServerLinkChanged(s.d.Ctx, id)
	}
}

// Applying marks server id as updating until then: Updating holds for it
// until then, so its link dropping meanwhile is no outage.
func (s *Service) Applying(id int64, until time.Time) {
	s.mu.Lock()
	n := s.nodes[id]
	n.state, n.until = nodeUpdating, until
	s.nodes[id] = n
	s.mu.Unlock()
	s.d.Host.ServerLinkChanged(s.d.Ctx, id)
}
