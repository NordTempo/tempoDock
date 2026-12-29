package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/cpbackup"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/update"
	"github.com/NordTempo/tempoDock/internal/version"
)

// The analytics store's container (ADR 0037). It runs the release's
// dock-analytics binary, which the control plane downloads for the
// analytics server's arch when analytics runs, mounted into a small base
// image: nothing to publish or pull from a private registry, and the
// store always matches this dock.
//
// Moving the store copies its database: the forwarders hold off, the old
// store streams its file through the control plane into a new, empty
// store on the new server, which restarts on it; once its events match,
// the new server becomes the analytics server and the old one's store,
// data and binary are removed. Events wait in every server's spool
// meanwhile, so none are lost.

type analyticsMove struct {
	from, to store.Server
}

const (
	storeStartTimeout = 15 * time.Minute

	storeMoveTimeout = 2 * time.Hour

	storeReadyTimeout = 2 * time.Minute

	storeRetryAfter = 30 * time.Second

	storeRetryDoublings = 7
)

// storeStart is how starting a store went, or updating it, which is the
// same call: the analytics store and the trace store have one each,
// under their state's mutex. A failed one is tried again by retryStores,
// and sooner by reading the store's status.
type storeStart struct {
	starting bool
	endedAt  time.Time
	failures int
	startErr string
}

func (s *storeStart) ended(err error) {
	s.starting, s.endedAt = false, now()
	if err == nil {
		s.forget()
		return
	}
	s.failures++
	s.startErr = err.Error()
}

func (s *storeStart) forget() { s.failures, s.startErr = 0, "" }

func (s *storeStart) rested(d time.Duration) bool {
	return !s.starting && now().Sub(s.endedAt) >= d
}

func (s *storeStart) backoff() time.Duration {
	return storeRetryAfter << min(s.failures, storeRetryDoublings)
}

// problem is what a status says about the last start: for a store that
// still answers on another version, that the update failed and that
// works goes on, else the error itself. The log has the error either way.
func (s *storeStart) problem(store, works, runningVersion string) string {
	if s.startErr == "" || runningVersion == "" || runningVersion == version.Version {
		return s.startErr
	}
	return fmt.Sprintf("Dock couldn't update the %s to %s. %s on the previous version. Dock keeps trying, and its log says what went wrong.", store, version.Version, works)
}

func (c *Core) retryStores() {
	c.analytics.mu.Lock()
	analytics, analyticsServer := (c.analytics.failures > 0 || c.analytics.unfilled) && c.analytics.rested(c.analytics.backoff()), c.analytics.serverID
	c.analytics.mu.Unlock()
	if analytics {
		c.ensureAnalyticsStore(analyticsServer)
	}
	c.traces.mu.Lock()
	traces, tracesServer := c.traces.failures > 0 && c.traces.rested(c.traces.backoff()), c.traces.serverID
	c.traces.mu.Unlock()
	if traces {
		c.ensureTraceStore(tracesServer)
	}
}

func (c *Core) ensureAnalyticsStore(serverID int64) {
	cl, _ := c.analyticsClient()
	if cl == nil || !c.online(serverID) {
		return
	}
	c.analytics.mu.Lock()

	if c.analytics.starting || c.analytics.moving != nil || c.analytics.client != cl {
		c.analytics.mu.Unlock()
		return
	}
	c.analytics.starting = true
	if c.analytics.failures == 0 {
		c.analytics.storeErr = ""
	}
	c.analytics.mu.Unlock()
	c.goCounted("starting the analytics store", func() {
		ctx, cancel := context.WithTimeout(c.ctx, storeStartTimeout)
		defer cancel()

		err := caughtErr(c.log, "starting the analytics store", func() error {
			if err := c.startStore(ctx, serverID, cl.Token); err != nil {
				return err
			}
			if err := c.restoreStoreBackup(ctx, cl); err != nil {
				err = fmt.Errorf("the analytics from the control plane's backup aren't in the store yet: %w. New visits wait for them, and Dock keeps trying. To go on without them, remove %s", err, c.storeBackupPath())
				c.setStoreErr(err)
				return err
			}
			return nil
		})
		c.analytics.mu.Lock()
		c.analytics.ended(err)
		c.analytics.mu.Unlock()
		if c.ctx.Err() != nil {
			return
		}
		c.publishAnalytics()
		if err != nil {
			c.log.Error("analytics: start the store", "server", serverID, "err", err)
			return
		}
		c.wakeForwarders()
		c.updateGeoIP()
		if serverID != c.localID {
			c.removeStrayStore(c.localID, true)
		}
	})
}

func (c *Core) publishAnalytics() {
	c.bus.publish(busEvent{serverStats: true, ev: apitypes.Event{Type: apitypes.EventAnalytics}})
}

func (c *Core) setStoreErr(err error) {
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	c.analytics.storeErr = ""
	if err != nil {
		c.analytics.storeErr = err.Error()
	}
}

func (c *Core) startStore(ctx context.Context, serverID int64, token string) error {
	spec, err := c.storeSpec(ctx, serverID, token)
	if err != nil {
		return err
	}
	if err := c.runtime(serverID).EnsureAnalyticsStore(ctx, spec); err != nil {
		return err
	}
	if c.cfg.Analytics.StoreBinary == "" {
		_ = update.PruneAnalytics(c.cfg.DataDir, version.Version)
	}
	return nil
}

func (c *Core) storeSpec(ctx context.Context, serverID int64, token string) (node.AnalyticsStoreSpec, error) {
	arch := runtime.GOARCH
	if serverID != c.localID {
		h := c.nodes.State(serverID).Hello
		if h.Protocol < remote.AnalyticsBinaryProtocol || h.Arch == "" {
			return node.AnalyticsStoreSpec{}, fmt.Errorf("the server runs dock %s, which can't run the analytics store; update it with `dock update`", h.Version)
		}
		arch = h.Arch
	}
	bin, sum, err := c.storeBinary(ctx, arch)
	if err != nil {
		return node.AnalyticsStoreSpec{}, err
	}
	return node.AnalyticsStoreSpec{
		Binary: bin, SHA256: sum, Token: token,
		MemoryBytes: max(int64(c.cfg.Analytics.StoreMemoryMB)<<20, analyticsMinMemory),
	}, nil
}

func (c *Core) storeBinary(ctx context.Context, arch string) (string, string, error) {
	c.analytics.binMu.Lock()
	defer c.analytics.binMu.Unlock()
	if p := c.cfg.Analytics.StoreBinary; p != "" {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", "", err
		}
		sum, err := update.HashFile(abs)
		if err != nil {
			return "", "", fmt.Errorf("[analytics] store_binary: %w", err)
		}
		return abs, sum, nil
	}
	bin, sum, err := update.StageAnalytics(ctx, c.updates.Source(), c.cfg.DataDir, version.Version, arch)
	if err != nil {
		return "", "", fmt.Errorf("download the analytics store for %s: %w", arch, err)
	}
	return bin, sum, nil
}

func (c *Core) removeStrayStore(serverID int64, wait bool) {
	cl, storeServer := c.analyticsClient()
	if cl == nil || serverID == storeServer {
		return
	}
	if serverID != c.localID && c.nodes.State(serverID).Hello.Protocol < remote.AnalyticsBinaryProtocol {
		return
	}
	c.goCounted("removing an analytics store left behind", func() {
		ctx, cancel := context.WithTimeout(c.ctx, storeStartTimeout)
		defer cancel()
		if wait {
			if _, err := c.readyStore(ctx, cl, 0); err != nil {
				return
			}
		} else if _, err := cl.Health(ctx); err != nil {
			return
		}

		if !c.analytics.writing.TryRLock() {
			return
		}
		defer c.analytics.writing.RUnlock()
		c.analytics.mu.Lock()
		busy := c.analytics.moving != nil || c.analytics.serverID == serverID
		c.analytics.mu.Unlock()
		if busy {
			return
		}
		if err := c.runtime(serverID).RemoveAnalyticsStore(ctx, node.StoreAnalytics); err != nil && c.ctx.Err() == nil {
			c.log.Warn("analytics: remove the store from a server that isn't the analytics server", "server", serverID, "err", err)
		}
	})
}

func (c *Core) readyStore(ctx context.Context, cl *analytics.Client, minEvents int64) (analytics.Health, error) {
	ctx, cancel := context.WithTimeout(ctx, storeReadyTimeout)
	defer cancel()
	wait := 250 * time.Millisecond
	for {
		h, err := cl.Health(ctx)
		if err == nil && h.Events >= minEvents {
			return h, nil
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = fmt.Errorf("it has %d events, not %d", h.Events, minEvents)
			}
			return h, fmt.Errorf("the store didn't answer in time: %w", err)
		case <-time.After(wait):
			wait = min(2*wait, 5*time.Second)
		}
	}
}

// AnalyticsStatus is Dock Analytics' state, for operators. A store that
// should run but doesn't answer, or didn't update, is started again, in
// the background: the page shows it starting, and why it failed if it
// does.
func (c *Core) AnalyticsStatus(ctx context.Context, a Actor) (apitypes.AnalyticsStatus, error) {
	if err := a.requirePlatform(PlatformView, "reading analytics status"); err != nil {
		return apitypes.AnalyticsStatus{}, err
	}
	out := apitypes.AnalyticsStatus{}

	c.analytics.mu.Lock()
	if m := c.analytics.moving; m != nil {
		out.MovingTo = m.to.Name
	}
	c.analytics.mu.Unlock()
	st, err := c.store.GetAnalyticsSettings(ctx)
	if store.IsNotFound(err) {
		out.Server = c.localName()
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Enabled = st.Enabled
	serverID := c.localID
	if st.ServerID != nil {
		serverID = *st.ServerID
	}
	srv, err := c.store.GetServer(ctx, serverID)
	if err != nil {
		return out, err
	}
	out.Server = srv.Name
	out.ServerOnline = c.online(serverID)
	cl, _ := c.analyticsClient()
	if cl != nil && out.ServerOnline {
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if h, err := cl.Health(hctx); err == nil {
			out.StoreRunning, out.StoreVersion, out.Events, out.StoreBytes, out.GeoIP = true, h.Version, h.Events, h.FileBytes, h.GeoIP
		}
		c.analytics.mu.Lock()
		retry := c.analytics.rested(storeRetryAfter) && (c.analytics.failures > 0 || !out.StoreRunning && c.analytics.storeErr != "")
		c.analytics.mu.Unlock()
		if retry {
			c.ensureAnalyticsStore(serverID)
		}
	}
	c.analytics.mu.Lock()
	out.Starting = c.analytics.starting
	out.Error = cmp.Or(c.analytics.storeErr, c.analytics.problem("analytics store", "Analytics still counts", out.StoreVersion))
	c.analytics.mu.Unlock()
	if out.MovingTo == out.Server {
		out.MovingTo = ""
	}
	return out, nil
}

// SetAnalyticsServer picks the server the store runs on (an empty name
// or the control plane's own: the control plane's server) and turns
// analytics on. A store that runs elsewhere moves there with its data, in
// the background (see the top of this file); the answer shows the move
// running, and analytics.moved or analytics.move_failed is audited at the
// end. When the old server is offline its data can't be copied: the move
// is refused unless req.StartEmpty, which starts the store empty and
// removes the old one when that server is back.
func (c *Core) SetAnalyticsServer(ctx context.Context, a Actor, req apitypes.SetAnalyticsServerRequest) (apitypes.AnalyticsStatus, error) {
	if err := a.requirePlatform(ServersManage, "choosing the analytics server"); err != nil {
		return apitypes.AnalyticsStatus{}, err
	}
	var target store.Server
	var err error
	if req.Server == "" {
		target, err = c.store.GetServer(ctx, c.localID)
	} else if target, err = c.store.GetServerByName(ctx, req.Server); store.IsNotFound(err) {
		return apitypes.AnalyticsStatus{}, notFound("server %q not found; see `dock server list`", req.Server)
	}
	if err != nil {
		return apitypes.AnalyticsStatus{}, err
	}
	var id *int64
	if !target.Local {
		id = &target.ID
	}

	c.analytics.switching.Lock()
	cl, old := c.analyticsClient()
	if cl == nil {
		err := c.startAnalyticsOn(ctx, a, target, id)
		c.analytics.switching.Unlock()
		if err != nil {
			return apitypes.AnalyticsStatus{}, err
		}
		c.audit(ctx, a, "analytics.server", nil, nil, target.Name, "analytics store on "+target.Name)
		return c.AnalyticsStatus(ctx, a)
	}
	c.analytics.switching.Unlock()
	if old != target.ID {
		from, err := c.store.GetServer(ctx, old)
		if err != nil {
			return apitypes.AnalyticsStatus{}, err
		}
		if err := c.startStoreMove(ctx, a, cl, from, target, req.StartEmpty); err != nil {
			return apitypes.AnalyticsStatus{}, err
		}
	}
	return c.AnalyticsStatus(ctx, a)
}

func (c *Core) startAnalyticsOn(ctx context.Context, a Actor, target store.Server, id *int64) error {
	prev, err := c.store.GetAnalyticsSettings(ctx)
	if err != nil && !store.IsNotFound(err) {
		return err
	}
	switch {
	case c.analyticsOff() && c.settingsServer(prev) != target.ID:
		return conflict("analytics is turned off and its data stays on its server; turn it on there first (`dock analytics on`), then move it to %s", target.Name)
	case err == nil && c.settingsServer(prev) != target.ID:
		if err := c.store.SetAnalyticsServer(ctx, store.SetAnalyticsServerParams{ServerID: id, UpdatedBy: a.Name, UpdatedAt: now()}); err != nil {
			return err
		}
		c.moveTraceStore(c.settingsServer(prev), target.ID)
	}
	return c.enableAnalyticsLocked(ctx, a.Name, id, false)
}

func (c *Core) settingsServer(st store.AnalyticsSetting) int64 {
	if st.ServerID != nil {
		return *st.ServerID
	}
	return c.localID
}

func (c *Core) startStoreMove(ctx context.Context, a Actor, cl *analytics.Client, from, to store.Server, startEmpty bool) error {
	if !c.online(to.ID) {
		return errf(apitypes.CodeServerOffline, "server %s is offline; move the analytics store once it is back", to.Name)
	}
	if !to.Local {
		if h := c.nodes.State(to.ID).Hello; h.Protocol < remote.AnalyticsBinaryProtocol {
			return invalid("server %s runs dock %s, which can't run the analytics store; update it with `dock update` first", to.Name, h.Version)
		}
	}
	copyData := c.online(from.ID)
	if !copyData && !startEmpty {
		return errf(apitypes.CodeServerOffline, "server %s holds the analytics data and is offline, so it can't be copied; move once it is back, or start empty on %s with `dock analytics server %s --start-empty` (the old data is removed when %s is back)", from.Name, to.Name, to.Name, from.Name)
	}
	c.analytics.mu.Lock()
	switch {
	case c.analytics.client != cl:

		c.analytics.mu.Unlock()
		return conflict("analytics was turned off or moved meanwhile; see `dock analytics`")
	case c.analytics.moving != nil:
		m := c.analytics.moving
		c.analytics.mu.Unlock()
		return conflict("the analytics store is moving to %s already; wait for that to finish", m.to.Name)
	case c.analytics.starting:
		c.analytics.mu.Unlock()
		return conflict("the analytics store is starting on %s; move it once it runs", from.Name)
	}
	m := &analyticsMove{from: from, to: to}
	c.analytics.moving = m
	c.analytics.mu.Unlock()
	how := "copying its data"
	if !copyData {
		how = "starting empty: " + from.Name + " is offline"
	}
	c.audit(ctx, a, "analytics.move", nil, nil, to.Name, fmt.Sprintf("started moving the analytics store from %s to %s, %s", from.Name, to.Name, how))
	c.goCounted("moving the analytics store", func() { c.runStoreMove(a, m, copyData) })
	return nil
}

func (c *Core) runStoreMove(a Actor, m *analyticsMove, copyData bool) {
	ctx, cancel := context.WithTimeout(c.ctx, storeMoveTimeout)
	defer cancel()

	moved, err := caught(c.log, "moving the analytics store", func() (string, error) { return c.moveStore(ctx, a, m, copyData) })
	c.analytics.mu.Lock()
	c.analytics.moving = nil
	c.analytics.mu.Unlock()
	if c.ctx.Err() != nil {
		return
	}
	if err != nil {
		err = fmt.Errorf("moving the analytics store to %s failed, it stays on %s: %w", m.to.Name, m.from.Name, err)
		c.setStoreErr(err)
		c.log.Error("analytics: move the store", "err", err)
		c.audit(context.WithoutCancel(ctx), a.platform(), "analytics.move_failed", nil, nil, m.to.Name, err.Error())
	} else {
		c.setStoreErr(nil)
		c.analytics.mu.Lock()
		c.analytics.forget()
		c.analytics.mu.Unlock()
		c.audit(context.WithoutCancel(ctx), a.platform(), "analytics.moved", nil, nil, m.to.Name, moved)
		if !copyData && c.online(m.from.ID) {

			c.removeStrayStore(m.from.ID, false)
		}
	}
	c.publishAnalytics()
	c.wakeForwarders()
}

func (c *Core) moveStore(ctx context.Context, a Actor, m *analyticsMove, copyData bool) (string, error) {
	st, err := c.store.GetAnalyticsSettings(ctx)
	if err != nil {
		return "", err
	}
	token, err := c.box.Open(st.Token, analyticsTokenAAD)
	if err != nil {
		return "", fmt.Errorf("open the analytics token: %w", err)
	}

	c.analytics.mu.Lock()
	c.analytics.runCancel()
	c.analytics.runCtx, c.analytics.runCancel = context.WithCancel(c.ctx)
	c.analytics.mu.Unlock()
	c.analytics.writing.Lock()
	defer c.analytics.writing.Unlock()

	var events, bytes int64
	if copyData {
		if events, bytes, err = c.copyStore(ctx, m, string(token)); err != nil {
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), storeStartTimeout)
			defer rcancel()
			if rerr := c.runtime(m.to.ID).RemoveAnalyticsStore(rctx, node.StoreAnalytics); rerr != nil {
				c.log.Warn("analytics: remove the partial copy; it goes when that server next connects", "server", m.to.Name, "err", rerr)
			}
			return "", err
		}
	} else {

		if err := c.runtime(m.to.ID).RemoveAnalyticsStore(ctx, node.StoreAnalytics); err != nil {
			return "", err
		}
		if err := c.startStore(ctx, m.to.ID, string(token)); err != nil {
			return "", err
		}
	}

	var id *int64
	if !m.to.Local {
		id = &m.to.ID
	}
	if err := c.store.SetAnalyticsServer(ctx, store.SetAnalyticsServerParams{ServerID: id, UpdatedBy: a.Name, UpdatedAt: now()}); err != nil {
		return "", err
	}
	st.ServerID = id
	c.moveTraceStore(m.from.ID, m.to.ID)
	if err := c.runAnalytics(ctx, st); err != nil {

		c.log.Error("analytics: forward to the moved store", "err", err)
	}
	if !copyData {
		return fmt.Sprintf("moved the analytics store from %s to %s, starting empty; the old store is removed when %s is back", m.from.Name, m.to.Name, m.from.Name), nil
	}
	summary := fmt.Sprintf("moved the analytics store from %s to %s with %d events (%s)", m.from.Name, m.to.Name, events, humanBytes(bytes))
	if err := c.runtime(m.from.ID).RemoveAnalyticsStore(ctx, node.StoreAnalytics); err != nil {
		c.log.Warn("analytics: remove the old store; it goes when that server next connects", "server", m.from.Name, "err", err)
		return summary + "; removing it from " + m.from.Name + " failed: " + err.Error(), nil
	}
	return summary + "; removed it from " + m.from.Name, nil
}

func (c *Core) copyStore(ctx context.Context, m *analyticsMove, token string) (int64, int64, error) {
	from, to := c.storeClient(m.from.ID, token), c.storeClient(m.to.ID, token)
	if _, err := c.readyStore(ctx, from, 0); err != nil {
		return 0, 0, fmt.Errorf("the store on %s doesn't answer, so its data can't be copied; wait for it to run (see `dock analytics server`): %w", m.from.Name, err)
	}

	if err := c.runtime(m.to.ID).RemoveAnalyticsStore(ctx, node.StoreAnalytics); err != nil {
		return 0, 0, err
	}
	if err := c.startStore(ctx, m.to.ID, token); err != nil {
		return 0, 0, err
	}
	if _, err := c.readyStore(ctx, to, 0); err != nil {
		return 0, 0, fmt.Errorf("the new store on %s: %w", m.to.Name, err)
	}
	snap, err := from.Snapshot(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("read the store on %s: %w", m.from.Name, err)
	}
	defer func() { _ = snap.Close() }()
	sum := sha256.New()
	got, err := to.Restore(ctx, io.TeeReader(snap, sum), snap.Size)
	if err != nil {
		return 0, 0, fmt.Errorf("copy to %s: %w", m.to.Name, err)
	}
	if want := hex.EncodeToString(sum.Sum(nil)); got.Bytes != snap.Size || got.SHA256 != want {
		return 0, 0, fmt.Errorf("the copy on %s doesn't match: %d of %d bytes arrived", m.to.Name, got.Bytes, snap.Size)
	}

	after, err := c.readyStore(ctx, to, snap.Events)
	if err != nil {
		return 0, 0, fmt.Errorf("the new store on %s after the copy: %w", m.to.Name, err)
	}
	if after.Events != snap.Events {
		return 0, 0, fmt.Errorf("the new store on %s has %d events, the copy %d", m.to.Name, after.Events, snap.Events)
	}
	return snap.Events, snap.Size, nil
}

var errAnalyticsOff = errors.New("analytics is off")

func (c *Core) analyticsSnapshot(ctx context.Context) (io.ReadCloser, int64, int64, error) {
	cl, _ := c.analyticsClient()
	if cl == nil {
		return nil, 0, 0, errAnalyticsOff
	}
	snap, err := cl.Snapshot(ctx)
	if err != nil {
		return nil, 0, 0, err
	}
	return snap, snap.Size, snap.Events, nil
}

func (c *Core) storeBackupWaits() bool {
	_, err := os.Stat(c.storeBackupPath())
	return err == nil
}

// restoreStoreBackup puts the analytics of the backup this control plane
// was restored from into the store. The files go only once their events
// are in it; until then a failure is tried again with the store's start.
func (c *Core) restoreStoreBackup(ctx context.Context, cl *analytics.Client) error {
	path := c.storeBackupPath()
	infoPath := c.storeBackupInfoPath()
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		c.storeFilled()
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var info cpbackup.AnalyticsInfo
	b, err := os.ReadFile(infoPath)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is missing, which says how much they are. Copy it there from the same backup of the control plane", infoPath)
	}
	if err == nil {
		err = json.Unmarshal(b, &info)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", infoPath, err)
	}

	c.analytics.mu.Lock()
	c.analytics.restoring = true
	c.analytics.runCancel()
	c.analytics.runCtx, c.analytics.runCancel = context.WithCancel(c.ctx)
	c.analytics.mu.Unlock()
	defer func() {
		c.analytics.mu.Lock()
		c.analytics.restoring = false
		c.analytics.mu.Unlock()
	}()
	c.analytics.writing.Lock()
	defer c.analytics.writing.Unlock()
	h, err := c.readyStore(ctx, cl, 0)
	if err != nil {
		return err
	}
	switch h.Events {
	case 0:
		got, err := cl.Restore(ctx, f, info.Bytes)
		if err != nil {
			return fmt.Errorf("the store didn't take them: %w", err)
		}
		if got.Bytes != info.Bytes {
			return fmt.Errorf("the store took %d of %d bytes", got.Bytes, info.Bytes)
		}

		if _, err := c.readyStore(ctx, cl, info.Events); err != nil {
			return err
		}
		c.log.Info("analytics: the store has the backup's data", "events", info.Events, "bytes", info.Bytes)
	case info.Events:
		c.log.Info("analytics: the store has the backup's data already", "events", h.Events)
	default:
		c.storeFilled()
		c.setStoreErr(fmt.Errorf("the analytics store already had %d events, so the %d from the control plane's backup weren't put in it. They stay in %s. Once you no longer need them, remove that file and restart Dock", h.Events, info.Events, path))
		return nil
	}
	c.storeFilled()
	if err := os.Remove(path); err != nil {
		return err
	}
	return os.Remove(infoPath)
}

func (c *Core) storeBackupPath() string {
	return filepath.Join(c.cfg.DataDir, cpbackup.AnalyticsFile)
}

func (c *Core) storeBackupInfoPath() string {
	return filepath.Join(c.cfg.DataDir, cpbackup.AnalyticsInfoFile)
}

func (c *Core) storeFilled() {
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	if c.analytics.unfilled {
		c.analytics.unfilled, c.analytics.storeErr = false, ""
	}
}
