package core

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/traces"
)

type tracesState struct {
	mu sync.Mutex

	switching sync.Mutex

	client   *analytics.Client
	serverID int64

	runCtx    context.Context
	runCancel context.CancelFunc

	keyEpoch int64

	reads chan struct{}

	forwarding map[spoolOf]bool

	storeStart
}

const traceStoreTimeout = storeStartTimeout

func (c *Core) runTraces(st store.AnalyticsSetting) error {
	token, err := c.box.Open(st.Token, analyticsTokenAAD)
	if err != nil {
		return fmt.Errorf("open the analytics token: %w", err)
	}
	serverID := c.localID
	if st.ServerID != nil {
		serverID = *st.ServerID
	}
	c.traces.mu.Lock()
	c.traces.serverID = serverID
	c.traces.client = c.traceClient(serverID, string(token))
	c.traces.keyEpoch = st.TracesKeyEpoch
	c.newTracesRun()
	c.traces.mu.Unlock()
	c.ensureTraceStore(serverID)

	c.pushAnalyticsToAll(c.ctx)
	c.forwardTracesFrom(c.localID)
	if c.nodes != nil {
		servers, err := c.store.ListServers(c.ctx)
		if err != nil {
			return err
		}
		for _, s := range servers {
			if !s.Local && c.online(s.ID) {
				c.forwardTracesFrom(s.ID)
			}
		}
	}
	return nil
}

func (c *Core) newTracesRun() {
	if c.traces.runCancel != nil {
		c.traces.runCancel()
	}
	c.traces.runCtx, c.traces.runCancel = context.WithCancel(c.ctx)
}

func (c *Core) traceClient(serverID int64, token string) *analytics.Client {
	return &analytics.Client{
		BaseURL: "http://traces",
		Token:   token,
		HTTP: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return c.runtime(serverID).DialAnalyticsStore(ctx, node.StoreTraces)
			},
			IdleConnTimeout: 90 * time.Second,
		}},
	}
}

func (c *Core) traceKey() []byte {
	c.traces.mu.Lock()
	defer c.traces.mu.Unlock()
	if c.traces.client == nil {
		return nil
	}
	return traces.KeyFrom(c.traces.client.Token, c.traces.keyEpoch)
}

func (c *Core) tracesClient() (*analytics.Client, int64) {
	c.traces.mu.Lock()
	defer c.traces.mu.Unlock()
	return c.traces.client, c.traces.serverID
}

func (c *Core) ensureTraceStore(serverID int64) {
	cl, _ := c.tracesClient()
	if cl == nil || !c.online(serverID) {
		return
	}
	c.traces.mu.Lock()
	if c.traces.starting || c.traces.client != cl {
		c.traces.mu.Unlock()
		return
	}
	c.traces.starting = true
	c.traces.mu.Unlock()
	c.goCounted("starting the trace store", func() {
		ctx, cancel := context.WithTimeout(c.ctx, traceStoreTimeout)
		defer cancel()

		err := caughtErr(c.log, "starting the trace store", func() error { return c.startTraceStore(ctx, serverID, cl.Token) })
		c.traces.mu.Lock()
		c.traces.ended(err)
		c.traces.mu.Unlock()
		if c.ctx.Err() != nil {
			return
		}
		c.publishAnalytics()
		if err != nil {
			c.log.Error("traces: start the trace store", "server", serverID, "err", err)
		}
	})
}

func (c *Core) startTraceStore(ctx context.Context, serverID int64, token string) error {
	if serverID != c.localID && c.nodes.State(serverID).Hello.Protocol < remote.TraceStoreProtocol {
		return fmt.Errorf("the server runs dock %s, which can't run the trace store; update it with `dock update`", c.nodes.State(serverID).Hello.Version)
	}
	spec, err := c.storeSpec(ctx, serverID, token)
	if err != nil {
		return err
	}
	spec.Kind, spec.MemoryBytes = node.StoreTraces, int64(c.cfg.Traces.StoreMemoryMB)<<20
	return c.runtime(serverID).EnsureAnalyticsStore(ctx, spec)
}

func (c *Core) tracesServerChanged(serverID int64) {
	cl, traceServer := c.tracesClient()
	switch {
	case cl == nil:
	case serverID == traceServer:
		c.ensureTraceStore(serverID)
		c.forwardTracesFrom(serverID)
	default:
		c.removeTraceStore(serverID)
		c.forwardTracesFrom(serverID)
	}
}

func (c *Core) removeTraceStore(serverID int64) {
	if serverID != c.localID && c.nodes.State(serverID).Hello.Protocol < remote.TraceStoreProtocol {
		return
	}
	c.goCounted("removing a trace store", func() {
		ctx, cancel := context.WithTimeout(c.ctx, traceStoreTimeout)
		defer cancel()
		if err := c.runtime(serverID).RemoveAnalyticsStore(ctx, node.StoreTraces); err != nil && c.ctx.Err() == nil {
			c.log.Warn("traces: remove a trace store from a server that isn't the analytics server", "server", serverID, "err", err)
		}
	})
}

func (c *Core) moveTraceStore(from, to int64) {
	c.traces.mu.Lock()
	cl := c.traces.client
	if cl == nil || from == to {
		c.traces.mu.Unlock()
		return
	}
	c.traces.serverID = to
	c.traces.client = c.traceClient(to, cl.Token)
	c.newTracesRun()
	c.traces.mu.Unlock()
	c.ensureTraceStore(to)
	c.wakeForwarders()
	if c.online(from) {
		c.removeTraceStore(from)
	}
}

const metricHoursDays = 90

func (c *Core) pruneTraces() {
	cl, _ := c.tracesClient()
	if cl == nil {
		return
	}
	before := now().AddDate(0, 0, -c.cfg.Traces.RetentionDays)
	c.goCounted("dropping old spans", func() {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Minute)
		defer cancel()
		hours := now().AddDate(0, 0, -metricHoursDays)
		if _, err := cl.PruneTraces(ctx, analytics.TracePrune{Before: before.UnixMilli(), HoursBefore: hours.UnixMilli()}); err != nil && c.ctx.Err() == nil {
			c.log.Warn("traces: drop old spans; the next day's prune drops them", "err", err)
		}
	})
}

// TracingStatus is tracing's state, for operators. A trace store that
// didn't start or update is started again, in the background, as the
// analytics store is.
func (c *Core) TracingStatus(ctx context.Context, a Actor) (apitypes.TracingStatus, error) {
	if err := a.requirePlatform(PlatformView, "reading the tracing status"); err != nil {
		return apitypes.TracingStatus{}, err
	}
	out := apitypes.TracingStatus{RetentionDays: c.cfg.Traces.RetentionDays, MemoryMB: c.cfg.Traces.StoreMemoryMB}
	st, err := c.store.GetAnalyticsSettings(ctx)
	if store.IsNotFound(err) {
		out.Server = c.localName()
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Enabled, out.KeyRotatedAt = st.TracesEnabled, st.TracesKeyRotatedAt
	serverID := c.localID
	if st.ServerID != nil {
		serverID = *st.ServerID
	}
	srv, err := c.store.GetServer(ctx, serverID)
	if err != nil {
		return out, err
	}
	out.Server, out.ServerOnline = srv.Name, c.online(serverID)
	if cl, _ := c.tracesClient(); cl != nil && out.ServerOnline {
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if h, err := cl.Health(hctx); err == nil {
			out.StoreRunning, out.StoreVersion, out.StoreBytes = true, h.Version, h.FileBytes
		}
		c.traces.mu.Lock()
		retry := c.traces.failures > 0 && c.traces.rested(storeRetryAfter)
		c.traces.mu.Unlock()
		if retry {
			c.ensureTraceStore(serverID)
		}
	}
	c.traces.mu.Lock()
	out.Starting, out.Error = c.traces.starting, c.traces.problem("trace store", "Tracing still works", out.StoreVersion)
	c.traces.mu.Unlock()
	return out, nil
}

// EnableTraces turns tracing on: the trace store starts on the analytics
// server (the control plane's own if none was chosen). It doesn't turn
// analytics on. Turning it on again changes nothing.
func (c *Core) EnableTraces(ctx context.Context, a Actor) (apitypes.TracingStatus, error) {
	if err := a.requirePlatform(PlatformSettings, "turning tracing on"); err != nil {
		return apitypes.TracingStatus{}, err
	}
	c.traces.switching.Lock()
	defer c.traces.switching.Unlock()
	if cl, _ := c.tracesClient(); cl == nil {
		sealed, err := c.box.Seal([]byte(newAnalyticsToken()), analyticsTokenAAD)
		if err != nil {
			return apitypes.TracingStatus{}, err
		}
		t := now()

		if err := c.store.CreateAnalyticsSettings(ctx, store.CreateAnalyticsSettingsParams{Token: sealed, UpdatedBy: a.Name, UpdatedAt: t}); err != nil {
			return apitypes.TracingStatus{}, err
		}
		if err := c.store.SetTracesEnabled(ctx, store.SetTracesEnabledParams{TracesEnabled: true, UpdatedBy: a.Name, UpdatedAt: t}); err != nil {
			return apitypes.TracingStatus{}, err
		}
		st, err := c.store.GetAnalyticsSettings(ctx)
		if err != nil {
			return apitypes.TracingStatus{}, err
		}
		if err := c.runTraces(st); err != nil {
			return apitypes.TracingStatus{}, err
		}
		c.applyAllRoutes(ctx)
		c.audit(ctx, a.platform(), "tracing.enable", nil, nil, "tracing", "turned tracing on")
	}
	return c.TracingStatus(ctx, a)
}

// RotateTraceKey revokes every trace ingest token: the trace key moves to
// its next epoch, the servers get the new key and Caddy's routes their
// new edge tokens. A container keeps the token it started with, so
// traced apps send nothing Dock keeps until their next deploy or restart.
// Operators, with a recent sign-in: it is how a leaked token is revoked.
func (c *Core) RotateTraceKey(ctx context.Context, a Actor) (apitypes.TracingStatus, error) {
	if err := a.requirePlatform(PlatformSettings, "rotating the trace key"); err != nil {
		return apitypes.TracingStatus{}, err
	}
	if err := a.requireRecent("rotating the trace key"); err != nil {
		return apitypes.TracingStatus{}, err
	}
	if cl, _ := c.tracesClient(); cl == nil {
		return apitypes.TracingStatus{}, conflict("tracing is off, so there are no trace tokens to revoke")
	}
	t := now()
	epoch, err := c.store.RotateTracesKey(ctx, store.RotateTracesKeyParams{TracesKeyRotatedAt: &t, UpdatedBy: a.Name, UpdatedAt: t})
	if err != nil {
		return apitypes.TracingStatus{}, err
	}
	c.traces.mu.Lock()
	c.traces.keyEpoch = epoch
	c.traces.mu.Unlock()
	c.pushAnalyticsToAll(ctx)
	c.applyAllRoutes(ctx)
	c.audit(ctx, a.platform(), "tracing.rotate_key", nil, nil, "tracing", "rotated the trace key: ingest tokens minted before stop working; traced services get new ones with their next deploy or restart")
	return c.TracingStatus(ctx, a)
}

// DisableTraces turns tracing off: the trace store and every span it
// holds are removed from the analytics server, which must be online. It
// is a conflict while the store starts, and a removal that fails leaves
// tracing on.
func (c *Core) DisableTraces(ctx context.Context, a Actor) (apitypes.TracingStatus, error) {
	if err := a.requirePlatform(PlatformSettings, "turning tracing off"); err != nil {
		return apitypes.TracingStatus{}, err
	}
	c.traces.switching.Lock()
	defer c.traces.switching.Unlock()
	if cl, serverID := c.tracesClient(); cl != nil {
		if !c.online(serverID) {
			return apitypes.TracingStatus{}, errf(apitypes.CodeServerOffline, "the analytics server is offline; turn tracing off once it is back, so its spans go with the trace store")
		}
		c.traces.mu.Lock()
		if c.traces.starting {
			c.traces.mu.Unlock()
			return apitypes.TracingStatus{}, conflict("the trace store is starting; turn tracing off once that is done (`dock tracing`)")
		}
		c.traces.client = nil
		c.newTracesRun()
		c.traces.mu.Unlock()
		if err := c.removeTraces(ctx, a, serverID); err != nil {
			c.traces.mu.Lock()
			c.traces.client = cl
			c.newTracesRun()
			c.traces.mu.Unlock()
			c.ensureTraceStore(serverID)
			c.wakeForwarders()
			return apitypes.TracingStatus{}, err
		}
		c.traces.mu.Lock()
		c.traces.forget()
		c.traces.mu.Unlock()
		c.wakeForwarders()
		c.pushAnalyticsToAll(ctx)
		c.applyAllRoutes(ctx)
		c.audit(ctx, a.platform(), "tracing.disable", nil, nil, "tracing", "turned tracing off and removed the trace store with its spans")
		c.publishAnalytics()
	}
	return c.TracingStatus(ctx, a)
}

func (c *Core) removeTraces(ctx context.Context, a Actor, serverID int64) error {
	ctx, cancel := context.WithTimeout(ctx, traceStoreTimeout)
	defer cancel()
	if err := c.runtime(serverID).RemoveAnalyticsStore(ctx, node.StoreTraces); err != nil {
		return fmt.Errorf("remove the trace store: %w", err)
	}
	return c.store.SetTracesEnabled(ctx, store.SetTracesEnabledParams{TracesEnabled: false, UpdatedBy: a.Name, UpdatedAt: now()})
}
