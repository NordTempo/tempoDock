package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/analytics/ingest"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sites"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Dock Analytics in the control plane (ADR 0037). Every server's ingest
// appends events to its own spool. Once analytics is enabled the control
// plane:
//
//   - keeps the store's container running on the analytics server, from
//     the release's binary (analytics_store.go: on start, on a move,
//     whenever that server reconnects, and when the status page finds it
//     down);
//   - makes a salt per UTC day and hands today's and tomorrow's to every
//     server (rotateSalts on the statistics tick, and on each connect);
//   - forwards every server's spool to the store: one goroutine per server
//     tails it over the node link, writes each batch to the store with its
//     position (so a batch written twice counts once) and acknowledges it.
//
// Nothing polls: tails are streams the node pushes into as events arrive,
// and a forwarder that can't run waits for a server to change state. Only
// a store that doesn't answer is retried, with backoff, while forwarding
// fails, and one that didn't start or update (retryStores).
type analyticsState struct {
	mu sync.Mutex

	saltDay int64

	forwarding map[spoolOf]bool

	wake chan struct{}

	client    *analytics.Client
	serverID  int64
	runCtx    context.Context
	runCancel context.CancelFunc

	writing sync.RWMutex

	storeStart
	storeErr string

	moving    *analyticsMove
	restoring bool

	binMu sync.Mutex

	public publicIndex

	switching sync.Mutex
	// off: an operator turned analytics off (ADR 0101). The ingests get no
	// salts, so they keep nothing, and a site's first domain doesn't turn
	// it on again.
	off bool

	pushing map[int64]*sync.Mutex
}

const analyticsMinMemory = 256 << 20

const dashboardParallel = 4

type spoolOf struct {
	server int64
	spool  node.Spool
}

func analyticsSource(sp spoolOf) string {
	src := analytics.ServerSource(sp.server)
	if sp.spool != node.SpoolEvents {
		src = string(sp.spool) + ":" + src
	}
	return src
}

func (c *Core) startAnalytics(ctx context.Context) error {
	c.analytics.wake = make(chan struct{})
	c.analytics.forwarding = map[spoolOf]bool{}
	c.sitewatch.ServersChanged(now())
	if err := c.assignPublicSlugs(ctx); err != nil {
		c.log.Error("analytics: give sites their public dashboard addresses", "err", err)
	}
	if hosts, err := c.loadPublicHosts(ctx); err == nil {
		c.analytics.public.hosts.Store(&hosts)
	} else {
		c.log.Error("analytics: read the public dashboards; they aren't served until a site changes", "err", err)
	}

	st, err := c.store.GetAnalyticsSettings(ctx)
	if err != nil && !store.IsNotFound(err) {
		return err
	}
	c.analytics.mu.Lock()
	c.analytics.off = err == nil && st.TurnedOff
	c.analytics.mu.Unlock()
	c.rotateSalts(ctx, now())
	if store.IsNotFound(err) {
		return nil
	}
	if st.TracesEnabled {
		if err := c.runTraces(st); err != nil {
			return err
		}
	}
	if !st.Enabled {
		return nil
	}
	return c.runAnalytics(ctx, st)
}

func (c *Core) analyticsOff() bool {
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	return c.analytics.off
}

func (c *Core) runAnalytics(ctx context.Context, st store.AnalyticsSetting) error {
	token, err := c.box.Open(st.Token, analyticsTokenAAD)
	if err != nil {
		return fmt.Errorf("open the analytics token: %w", err)
	}
	serverID := c.localID
	if st.ServerID != nil {
		serverID = *st.ServerID
	}
	c.analytics.mu.Lock()
	if c.analytics.runCancel != nil {
		c.analytics.runCancel()
	}
	c.analytics.runCtx, c.analytics.runCancel = context.WithCancel(c.ctx)
	c.analytics.serverID = serverID
	c.analytics.client = c.storeClient(serverID, string(token))
	c.analytics.mu.Unlock()
	c.ensureAnalyticsStore(serverID)
	c.forwardFrom(c.localID)
	if c.nodes != nil {
		servers, err := c.store.ListServers(ctx)
		if err != nil {
			return err
		}
		for _, s := range servers {
			if !s.Local && c.online(s.ID) {
				c.forwardFrom(s.ID)
			}
		}
	}
	return nil
}

func (c *Core) storeClient(serverID int64, token string) *analytics.Client {
	return &analytics.Client{
		BaseURL: "http://analytics",
		Token:   token,
		Limits: analytics.StoreLimits{
			SiteDayEvents:      c.cfg.Analytics.SiteDayEvents,
			SiteDayReplayBytes: c.cfg.Analytics.SiteDayReplayMB << 20,
			MaxBytes:           c.cfg.Analytics.MaxGB << 30,
		},
		HTTP: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return c.runtime(serverID).DialAnalyticsStore(ctx, node.StoreAnalytics)
			},

			MaxIdleConnsPerHost: dashboardParallel,
			IdleConnTimeout:     90 * time.Second,
		}},
	}
}

func (c *Core) analyticsClient() (*analytics.Client, int64) {
	cl, id, _ := c.analyticsRun()
	return cl, id
}

func (c *Core) analyticsRun() (*analytics.Client, int64, context.Context) {
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	return c.analytics.client, c.analytics.serverID, c.analytics.runCtx
}

func (c *Core) pruneAnalytics() {
	cl, _ := c.analyticsClient()
	if cl == nil {
		return
	}
	c.goCounted("pruning analytics data", func() {
		ctx, cancel := context.WithTimeout(c.ctx, time.Hour)
		defer cancel()
		siteRows, err := c.store.ListAllSites(ctx)
		if err != nil {
			return
		}
		defaults, err := c.sites.Defaults(ctx)
		if err != nil {
			return
		}
		for _, s := range siteRows {
			set := sites.Merge(defaults, sites.Overrides(store.Site{Settings: s.Settings}))
			t := now()
			q := analytics.PruneQuery{Site: s.ID, Before: t.AddDate(0, 0, -*set.EventRetentionDays).UnixMilli(),
				ErrorsBefore: t.AddDate(0, 0, -*set.ErrorRetentionDays).UnixMilli()}
			_, err := cl.Prune(ctx, q)
			if err == nil {
				_, err = cl.PruneReplays(ctx, analytics.ReplayPrune{Site: s.ID, Before: t.AddDate(0, 0, -*set.ReplayRetentionDays).UnixMilli()})
			}
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				c.log.Warn("analytics: retention; trying again tomorrow", "site", s.ID, "err", err)

				if errors.Is(err, analytics.ErrOffline) {
					return
				}
			}
		}
	})
}

func (c *Core) updateGeoIP() {
	cl, _ := c.analyticsClient()
	if cl == nil {
		return
	}
	c.goCounted("updating the location database", func() {

		for attempt := range 5 {
			ctx, cancel := context.WithTimeout(c.ctx, 15*time.Minute)
			_, err := cl.UpdateGeoIP(ctx)
			cancel()
			if err == nil || c.ctx.Err() != nil {
				return
			}
			if !errors.Is(err, analytics.ErrOffline) || attempt == 4 {
				c.log.Warn("analytics: the location database couldn't be updated; locations stay as they were", "err", err)
				return
			}
			select {
			case <-c.ctx.Done():
				return
			case <-time.After(time.Duration(attempt+1) * 2 * time.Second):
			}
		}
	})
}

func (c *Core) analyticsServerChanged(serverID int64, online bool) {
	c.sitewatch.ServersChanged(now())
	if online {
		c.tracesServerChanged(serverID)
		c.pushSalts(serverID)
		if cl, storeServer := c.analyticsClient(); cl != nil {
			if serverID == storeServer {
				c.ensureAnalyticsStore(serverID)
			} else {
				c.removeStrayStore(serverID, false)
			}
			c.forwardFrom(serverID)
		}
	}
	c.wakeForwarders()
}

func (c *Core) wakeForwarders() {
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	if c.analytics.wake != nil {
		close(c.analytics.wake)
	}
	c.analytics.wake = make(chan struct{})
}

func (c *Core) waitWake() <-chan struct{} {
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	return c.analytics.wake
}

func (c *Core) rotateSalts(ctx context.Context, t time.Time) {
	today := ingest.Day(t)
	c.analytics.mu.Lock()
	done := c.analytics.saltDay >= today
	c.analytics.mu.Unlock()
	if done {

		return
	}
	for _, d := range []int64{today, today + 1} {
		salt := make([]byte, ingest.SaltBytes)
		_, _ = rand.Read(salt)
		sealed, err := c.box.Seal(salt, saltAAD(d))
		if err == nil {
			err = c.store.AddAnalyticsSalt(ctx, store.AddAnalyticsSaltParams{Day: d, Salt: sealed})
		}
		if err != nil {
			c.log.Error("analytics: make a salt", "err", err)
			return
		}
	}
	if err := c.store.DeleteAnalyticsSaltsBefore(ctx, today); err != nil {
		c.log.Error("analytics: delete old salts", "err", err)
		return
	}
	c.rotateYearSalts(ctx, t)
	c.analytics.mu.Lock()
	c.analytics.saltDay = today
	c.analytics.mu.Unlock()
	c.updateGeoIP()
	c.pruneAnalytics()
	c.pruneTraces()
	c.pushSalts(c.localID)
	if c.nodes == nil {
		return
	}
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return
	}
	for _, s := range servers {
		if !s.Local && c.online(s.ID) {
			c.pushSalts(s.ID)
		}
	}
}

// rotateYearSalts makes this year's and next year's salts for person IDs
// (ADR 0122), once each, so next year's is there before the year turns,
// and deletes older years'. A failure is logged and left for the next
// day's rotation: it never holds up the daily salts, and a missing yearly
// salt only means no person IDs.
func (c *Core) rotateYearSalts(ctx context.Context, t time.Time) {
	year := int64(t.UTC().Year())
	for _, y := range []int64{year, year + 1} {
		salt := make([]byte, ingest.SaltBytes)
		_, _ = rand.Read(salt)
		sealed, err := c.box.Seal(salt, yearSaltAAD(y))
		if err == nil {
			err = c.store.AddAnalyticsYearSalt(ctx, store.AddAnalyticsYearSaltParams{Year: y, Salt: sealed})
		}
		if err != nil {
			c.log.Error("analytics: make a yearly salt", "err", err)
		}
	}
	if err := c.store.DeleteAnalyticsYearSaltsBefore(ctx, year); err != nil {
		c.log.Error("analytics: delete old yearly salts", "err", err)
	}
}

func (c *Core) pushSalts(serverID int64) {
	c.goCounted("handing a server its analytics rules", func() {
		lock := c.pushLock(serverID)
		lock.Lock()
		defer lock.Unlock()
		ctx, cancel := context.WithTimeout(c.ctx, time.Minute)
		defer cancel()
		cfg, err := c.analyticsConfig(ctx)
		if err != nil {
			c.log.Error("analytics: hand-out incomplete", "err", err)
		}
		if cfg.Salts == nil {
			return
		}
		if err := c.runtime(serverID).SetAnalytics(ctx, cfg); err != nil && c.ctx.Err() == nil {
			c.log.Warn("analytics: hand out salts; this server's sites go uncounted until it gets them", "server", serverID, "err", err)
		}
	})
}

func (c *Core) pushLock(serverID int64) *sync.Mutex {
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	if c.analytics.pushing == nil {
		c.analytics.pushing = map[int64]*sync.Mutex{}
	}
	l := c.analytics.pushing[serverID]
	if l == nil {
		l = new(sync.Mutex)
		c.analytics.pushing[serverID] = l
	}
	return l
}

func (c *Core) analyticsConfig(ctx context.Context) (node.AnalyticsConfig, error) {
	rows, err := c.store.ListAnalyticsSalts(ctx, ingest.Day(now()))
	if err != nil {
		return node.AnalyticsConfig{}, err
	}
	cfg := node.AnalyticsConfig{Salts: make(map[int64][]byte, len(rows))}
	cfg.TraceKey = c.traceKey()
	if c.analyticsOff() {
		return cfg, nil // no salts: the ingests keep nothing (ADR 0101)
	}
	for _, r := range rows {
		if salt, err := c.box.Open(r.Salt, saltAAD(r.Day)); err == nil {
			cfg.Salts[r.Day] = salt
		}
	}
	siteRows, err := c.store.ListLiveSites(ctx)
	if err != nil {
		return cfg, fmt.Errorf("read site rules; the servers keep the ones they have: %w", err)
	}
	defaults, err := c.sites.Defaults(ctx)
	if err != nil {
		return cfg, fmt.Errorf("read site rules; the servers keep the ones they have: %w", err)
	}
	cfg.Sites = map[int64]node.SiteRules{}
	for _, s := range siteRows {
		set := sites.Merge(defaults, sites.Overrides(store.Site{Settings: s.Settings}))
		r := node.SiteRules{ExcludedPaths: *set.ExcludedPaths, IgnoredIPs: *set.IgnoredIPs, ErrorsOff: !*set.ErrorsAndVitals,
			Remember: *set.RememberVisitors}
		if *set.Replay {
			r.ReplayPercent, r.MaskAllText = *set.ReplaySampleRate, *set.MaskAllText
		}

		if *set.Consent == apitypes.ConsentAll || (*set.Consent == apitypes.ConsentReplay && r.ReplayPercent > 0) {
			r.Consent = *set.Consent
		}
		if len(r.ExcludedPaths) > 0 || len(r.IgnoredIPs) > 0 || r.ErrorsOff || r.ReplayPercent > 0 || r.Consent != "" || r.Remember {
			cfg.Sites[s.ID] = r
		}
	}
	years, err := c.store.ListAnalyticsYearSalts(ctx, int64(now().UTC().Year()))
	if err != nil {
		return cfg, fmt.Errorf("read the yearly salts; no visitor is remembered until they are handed out: %w", err)
	}
	cfg.YearSalts = make(map[int][]byte, len(years))
	for _, r := range years {
		if salt, err := c.box.Open(r.Salt, yearSaltAAD(r.Year)); err == nil {
			cfg.YearSalts[int(r.Year)] = salt
		}
	}
	return cfg, nil
}

func (c *Core) analyticsSitesChanged(ctx context.Context) {
	c.publicSitesChanged(ctx)
	c.pushAnalyticsToAll(ctx)
}

func (c *Core) pushAnalyticsToAll(ctx context.Context) {
	c.pushSalts(c.localID)
	if c.nodes == nil {
		return
	}
	servers, err := c.store.ListServers(ctx)
	if err != nil {
		return
	}
	for _, s := range servers {
		if !s.Local && c.online(s.ID) {
			c.pushSalts(s.ID)
		}
	}
}

func (c *Core) forwardFrom(serverID int64) {
	c.analytics.mu.Lock()
	defer c.analytics.mu.Unlock()
	if c.ctx.Err() != nil {
		return
	}
	for _, which := range []node.Spool{node.SpoolEvents, node.SpoolReplay} {
		sp := spoolOf{serverID, which}
		if !c.analytics.forwarding[sp] {
			c.analytics.forwarding[sp] = true
			c.goCounted("forwarding a server's analytics", func() { c.forward(sp) })
		}
	}
}

var errNotReady = errors.New("not ready")

const (
	forwardRetryMin = time.Second
	forwardRetryMax = 30 * time.Second
)

func (c *Core) forward(sp spoolOf) {
	serverID := sp.server
	defer func() {
		c.analytics.mu.Lock()
		delete(c.analytics.forwarding, sp)
		c.analytics.mu.Unlock()
	}()
	retry := forwardRetryMin
	for c.ctx.Err() == nil {
		wake := c.waitWake()

		err := caughtErr(c.log, "forwarding a server's analytics", func() error { return c.forwardOnce(sp) })
		var timer <-chan time.Time
		switch {
		case err == nil:
			retry = forwardRetryMin
		case errors.Is(err, errNotReady):
			retry = forwardRetryMin
		case store.IsNotFound(err):
			return
		default:
			c.log.Warn("analytics: forward events", "server", serverID, "err", err, "retry", retry)
			timer = time.After(retry)
			retry = min(2*retry, forwardRetryMax)
		}
		select {
		case <-c.ctx.Done():
			return
		case <-wake:
		case <-timer:
		}
	}
}

var errTailEnded = errors.New("the server's spool stopped streaming; see its daemon's log")

func (c *Core) forwardOnce(sp spoolOf) error {
	serverID := sp.server
	if serverID != c.localID {

		if _, err := c.store.GetServer(c.ctx, serverID); err != nil {
			return err
		}
	}

	cl, storeServer, run := c.analyticsRun()
	if !c.analytics.writing.TryRLock() {
		return errNotReady
	}
	defer c.analytics.writing.RUnlock()
	c.analytics.mu.Lock()
	held := c.analytics.moving != nil || c.analytics.restoring
	c.analytics.mu.Unlock()
	if held || cl == nil || !c.online(serverID) || !c.online(storeServer) {
		return errNotReady
	}
	if sp.spool == node.SpoolReplay && serverID != c.localID && c.nodes.State(serverID).Hello.Protocol < remote.ReplayProtocol {
		return errNotReady
	}
	source := analyticsSource(sp)
	ctx, cancel := context.WithCancel(run)
	defer cancel()
	cur, err := cl.Cursor(ctx, source)
	if err != nil {
		return err
	}
	rt := c.runtime(serverID)
	tail, err := rt.TailSpool(ctx, sp.spool, cur)
	if err != nil {
		return err
	}
	for b := range tail {
		if b.Skipped {
			c.log.Warn("analytics: a server's spool was full and dropped events before they reached the store", "server", serverID)
		}
		if sp.spool == node.SpoolReplay {
			res, err := cl.WriteReplayLines(ctx, source, b.Position, b.Events)
			if err != nil {
				return err
			}
			c.overBudget(res, "replay recordings", "site_day_replay_mb")
		} else {
			res, err := cl.WriteLines(ctx, source, b.Position, b.Events)
			if err != nil {
				return err
			}
			c.overBudget(res, "events", "site_day_events")
			c.sitewatch.Forwarded(ctx, res, b.Events)
			c.errorIssues.Frontend(serverID, b.Events)
		}
		if err := rt.AckSpool(ctx, sp.spool, b.Position, b.Count); err != nil {

			return err
		}
	}
	switch {
	case ctx.Err() != nil, !c.online(serverID):
		return errNotReady
	}
	return errTailEnded
}

func newAnalyticsToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// EnableAnalytics turns Dock Analytics on (ADR 0037): the store starts on
// the analytics server and every server's spool is forwarded to it. It is
// idempotent; sites call it when the first one is created.
func (c *Core) EnableAnalytics(ctx context.Context, a Actor) error {
	if err := a.requirePlatform(PlatformSettings, "turning analytics on"); err != nil {
		return err
	}
	return c.enableAnalytics(ctx, a.Name, nil, false)
}

func (c *Core) enableAnalytics(ctx context.Context, by string, serverID *int64, bySite bool) error {
	c.analytics.switching.Lock()
	defer c.analytics.switching.Unlock()
	return c.enableAnalyticsLocked(ctx, by, serverID, bySite)
}

func (c *Core) enableAnalyticsLocked(ctx context.Context, by string, serverID *int64, bySite bool) error {
	if cl, _ := c.analyticsClient(); cl != nil {
		return nil
	}
	wasOff := c.analyticsOff()
	if wasOff && bySite {
		return errAnalyticsTurnedOff
	}
	sealed, err := c.box.Seal([]byte(newAnalyticsToken()), analyticsTokenAAD)
	if err != nil {
		return err
	}
	t := now()
	if err := c.store.CreateAnalyticsSettings(ctx, store.CreateAnalyticsSettingsParams{Token: sealed, ServerID: serverID, UpdatedBy: by, UpdatedAt: t}); err != nil {
		return err
	}
	if err := c.store.SetAnalyticsEnabled(ctx, store.SetAnalyticsEnabledParams{UpdatedBy: by, UpdatedAt: t}); err != nil {
		return err
	}
	st, err := c.store.GetAnalyticsSettings(ctx)
	if err != nil {
		return err
	}
	c.analytics.mu.Lock()
	c.analytics.off = false
	c.analytics.mu.Unlock()
	if wasOff {

		defer c.pushAnalyticsToAll(context.WithoutCancel(ctx))
	}
	return c.runAnalytics(ctx, st)
}

var errAnalyticsTurnedOff = conflict("Dock Analytics is turned off on this platform; a platform operator turns it on in Console › Features (`dock analytics on`)")

func (c *Core) overBudget(res analytics.WriteResult, what, setting string) {
	for _, site := range res.OverBudget {
		c.log.Warn("analytics: a site is past its "+what+" for today; the rest of today's are dropped. If that is real traffic, raise [analytics] "+setting, "site", site)
	}
}
