package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/hostnames"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Remote servers (ADR 0014). The hub calls NodeStore during handshakes and
// joins, and NodeStatus whenever a server's link goes up or down. Each
// remote server that has connected since the daemon started gets one
// watcher goroutine: it follows the server's container events (across
// reconnects) and runs the reconnect procedure (reconnected) whenever the
// server comes online. Nothing polls: a watcher waits on its event channel
// and on its kick channel.

const nodeStatusTimeout = 5 * time.Second

type serverState struct {
	kick chan struct{}
	stop context.CancelFunc

	revoked bool
}

func (c *Core) setRevoked(serverID int64, on bool) {
	c.serversMu.Lock()
	defer c.serversMu.Unlock()
	c.stateLocked(serverID).revoked = on
}

func (c *Core) isRevoked(serverID int64) bool {
	c.serversMu.Lock()
	defer c.serversMu.Unlock()
	st := c.servers[serverID]
	return st != nil && st.revoked
}

func (c *Core) stateLocked(serverID int64) *serverState {
	st := c.servers[serverID]
	if st == nil {
		st = &serverState{}
		c.servers[serverID] = st
	}
	return st
}

func (c *Core) forgetServer(serverID int64) {
	c.serversMu.Lock()
	defer c.serversMu.Unlock()
	if st := c.servers[serverID]; st != nil && st.stop != nil {
		st.stop()
	}
	delete(c.servers, serverID)
	c.inventory.forget(serverID)
}

// NodeStore is the hub's view of the servers and join_tokens tables, for
// remote.HubOptions.Store.
func (c *Core) NodeStore() remote.Store { return nodeStore{c} }

type nodeStore struct{ c *Core }

// NodeKey implements remote.Store.
func (s nodeStore) NodeKey(ctx context.Context, fingerprint string) (remote.NodeKey, bool, error) {
	srv, err := s.c.store.GetServerByFingerprint(ctx, fingerprint)
	if store.IsNotFound(err) {
		return remote.NodeKey{}, false, nil
	}
	if err != nil {
		return remote.NodeKey{}, false, err
	}
	next := srv.NextKeyFingerprint != nil && *srv.NextKeyFingerprint == fingerprint
	return remote.NodeKey{ID: srv.ID, Name: srv.Name, Next: next}, true, nil
}

// Join implements remote.Store: in one transaction it consumes the token,
// creates (or re-keys a revoked) server with the node's key and facts, and
// records which server the token made.
func (s nodeStore) Join(ctx context.Context, req remote.JoinRequest) (remote.Server, error) {
	c := s.c
	var srv store.Server
	var tok store.JoinToken
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		t := now()
		var err error
		tok, err = q.ConsumeJoinToken(ctx, store.ConsumeJoinTokenParams{Now: &t, Hash: req.SecretHash})
		if store.IsNotFound(err) {
			return remote.ErrJoinRejected
		}
		if err != nil {
			return err
		}
		if err := keyUnused(ctx, q, req.Fingerprint); err != nil {
			return fmt.Errorf("%w: %w", remote.ErrJoinRejected, err)
		}
		srv, err = q.RegisterNodeServer(ctx, store.RegisterNodeServerParams{
			Name: tok.ServerName, AcceptsProduction: tok.AcceptsProduction, AcceptsNonProduction: tok.AcceptsNonProduction,
			Builder: tok.Builder, KeyFingerprint: req.Fingerprint,
		})
		if store.IsNotFound(err) {
			return fmt.Errorf("%w: a server named %s already exists; remove or revoke it on the control plane, then add it again", remote.ErrJoinRejected, tok.ServerName)
		}
		if err != nil {
			return err
		}
		if srv, err = q.SetServerHello(ctx, helloParams(srv.ID, req.Hello, t)); err != nil {
			return err
		}
		if base := joinBaseDomain(srv, req.Hello); base != "" {
			if srv, err = q.SetServerBaseDomain(ctx, store.SetServerBaseDomainParams{BaseDomain: base, ID: srv.ID}); err != nil {
				return err
			}
		}
		if err := wantJoinTunnel(ctx, q, srv, tok, t); err != nil {
			return err
		}
		return q.SetJoinTokenServer(ctx, store.SetJoinTokenServerParams{ServerID: srv.ID, ID: tok.ID})
	})
	if err != nil {
		return remote.Server{}, err
	}
	c.setRevoked(srv.ID, false)
	c.kickCloudflare()
	c.audit(ctx, System, "server.join", nil, nil, "server "+srv.Name,
		fmt.Sprintf("server %s joined from %s with a token from %s (dock %s, key %s)", srv.Name, req.RemoteAddr, tok.CreatedBy, req.Hello.Version, req.Fingerprint))
	c.publishServer(ctx, srv.ID)
	return remote.Server{ID: srv.ID, Name: srv.Name}, nil
}

// wantJoinTunnel has Dock create a Cloudflare tunnel for a server that
// joined with a token from `dock server add --tunnel` (ADR 0036), unless
// it already has one (a revoked server joining again).
func wantJoinTunnel(ctx context.Context, q *store.Queries, srv store.Server, tok store.JoinToken, t time.Time) error {
	if tok.CloudflareID == nil {
		return nil
	}
	if _, err := q.GetCloudflareTunnelByServer(ctx, &srv.ID); err == nil || !store.IsNotFound(err) {
		return err
	}
	_, err := q.CreateCloudflareTunnel(ctx, store.CreateCloudflareTunnelParams{
		ServerID: &srv.ID, ServerName: srv.Name, ConnectionID: *tok.CloudflareID, Status: "pending", UpdatedAt: t,
	})
	return err
}

func joinBaseDomain(srv store.Server, h remote.Hello) string {
	if srv.BaseDomain != "" || h.BaseDomain == "" {
		return ""
	}
	base, err := hostnames.Normalize(strings.TrimPrefix(strings.TrimSpace(h.BaseDomain), "*."))
	if err != nil {
		return ""
	}
	return base
}

// SetNextKey implements remote.Store. The node only names its new key
// (it proves owning it when it reconnects), so a fingerprint that is
// already any server's key or next key is refused: otherwise a node could
// claim another server's key and have that server's connections taken
// for its own.
func (s nodeStore) SetNextKey(ctx context.Context, serverID int64, fingerprint string) error {
	return s.c.store.Tx(ctx, func(q *store.Queries) error {
		if err := keyUnused(ctx, q, fingerprint); err != nil {
			return err
		}
		n, err := q.SetServerNextKey(ctx, store.SetServerNextKeyParams{Fingerprint: fingerprint, ID: serverID})
		if err == nil && n == 0 {
			err = errors.New("the server was revoked or removed during the key rotation")
		}
		return err
	})
}

func keyUnused(ctx context.Context, q *store.Queries, fingerprint string) error {
	srv, err := q.GetServerByFingerprint(ctx, fingerprint)
	switch {
	case store.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("key %s already belongs to server %s", fingerprint, srv.Name)
}

// PromoteKey implements remote.Store.
func (s nodeStore) PromoteKey(ctx context.Context, serverID int64) error {
	return s.c.store.Tx(ctx, func(q *store.Queries) error {
		srv, err := q.GetServer(ctx, serverID)
		if err != nil {
			return err
		}
		if srv.NextKeyFingerprint == nil {
			return errors.New("no key rotation in progress")
		}
		_, err = q.PromoteServerKey(ctx, store.PromoteServerKeyParams{ID: serverID, Fingerprint: *srv.NextKeyFingerprint})
		return err
	})
}

func helloParams(serverID int64, h remote.Hello, t time.Time) store.SetServerHelloParams {
	ips := h.PublicIPs
	if ips == nil {
		ips = []string{}
	}
	raw, _ := json.Marshal(ips)
	ingress := string(h.Ingress)
	if ingress == "" {
		ingress = string(remote.IngressDirect)
	}
	return store.SetServerHelloParams{
		Version: h.Version, DockerVersion: h.DockerVersion, Ingress: ingress, PublicIps: string(raw),
		TunnelHostname: h.TunnelHostname, MemoryBytes: toInt64(h.MemoryTotal), PlainHttp: h.PlainHTTP, Now: &t, ID: serverID,
	}
}

// NodeStatus is remote.HubOptions.OnStatus: it records a remote server's
// link coming up (with its hello facts) or going down, publishes the
// change, and on every connect has the server's watcher reconcile it
// (which tells members it is back).
func (c *Core) NodeStatus(s remote.State) {
	if c.ctx.Err() != nil || s.Status != remote.StatusOffline && c.isRevoked(s.ServerID) {
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, nodeStatusTimeout)
	defer cancel()
	t := now()
	var err error
	switch s.Status {
	case remote.StatusOnline, remote.StatusIncompatible:
		var srv store.Server
		prev, _ := c.store.GetServer(ctx, s.ServerID)
		srv, err = c.store.SetServerHello(ctx, helloParams(s.ServerID, s.Hello, t))
		if store.IsNotFound(err) {
			return
		}
		if err == nil {
			if prev.PublicIps != srv.PublicIps || prev.Ingress != srv.Ingress {
				c.dnsConns.RetryServer(ctx, srv.ID)
			}
			c.wantWildcard(srv)
			c.firewallReported(ctx, srv.ID, srv.Name, "dock-node", s.Hello.FirewallApplied)
		}
	default:
		err = c.store.SetServerDisconnected(ctx, store.SetServerDisconnectedParams{Now: &t, Reason: "connection lost", ID: s.ServerID})
	}
	if err != nil {
		c.log.Error("record server status", "server", s.Server, "status", s.Status, "err", err)
	}
	c.publishServer(ctx, s.ServerID)
	if s.Status == remote.StatusOnline {
		c.kickServer(s.ServerID)
	} else {
		c.serverLinkChanged(ctx, s.ServerID)
	}
	c.analyticsServerChanged(s.ServerID, s.Status == remote.StatusOnline)
}

func (c *Core) kickServer(serverID int64) {
	c.serversMu.Lock()
	defer c.serversMu.Unlock()

	if c.ctx.Err() != nil || c.nodes == nil || serverID == c.localID {
		return
	}
	st := c.stateLocked(serverID)
	if st.kick == nil {
		st.kick = make(chan struct{}, 1)
		ctx, stop := context.WithCancel(c.ctx)
		st.stop = stop
		c.wg.Add(1)
		c.goCaught("watching a server", func() { c.watchServer(ctx, serverID, st.kick) })
	}
	select {
	case st.kick <- struct{}{}:
	default:
	}
}

func (c *Core) watchServer(ctx context.Context, serverID int64, kick <-chan struct{}) {
	defer c.wg.Done()
	events, err := c.nodes.Events(ctx, serverID)
	if err != nil {
		c.log.Error("follow server events", "server", serverID, "err", err)
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-kick:
			c.safely("bringing a reconnected server in line", func() { c.reconnected(ctx, serverID) })
		case ev, ok := <-events:
			if !ok {
				return
			}
			if ev.Action == remote.ActionResync {
				c.safely("resyncing a server", func() { c.resyncServer(ctx, serverID) })
				continue
			}
			c.containerEvent(ctx, serverID, ev)
		}
	}
}

func (c *Core) resyncServer(ctx context.Context, serverID int64) {
	if rt := c.connected(serverID); rt != nil {
		if err := c.reconcileServer(ctx, serverID, rt, false); err != nil {
			c.log.Warn("resync server", "server", serverID, "err", err)
		}
		c.followServer(ctx, serverID)
	}
}

// reconnected brings a server that just connected in line with the
// database (ADR 0014 section 5): containers of failed and superseded
// releases are removed, stateful releases cut short while it was away are
// started again, service statuses are read before members hear it is back
// (so no page shows it online with no statuses), its routes are applied
// again (the control plane is the source of truth), it runs the Cloudflare
// tunnel Dock runs for it, its domains in Cloudflare follow, and its
// containers are followed again for errors and log drains.
func (c *Core) reconnected(ctx context.Context, serverID int64) {
	rt := c.connected(serverID)
	if rt == nil {
		return
	}
	if err := c.startInterrupted(ctx, serverID, rt); err != nil {
		c.log.Warn("server reconnected: remove leftover containers and start interrupted releases", "server", serverID, "err", err)
	}
	if err := c.reconcileServer(ctx, serverID, rt, true); err != nil {
		c.log.Warn("server reconnected: reconcile", "server", serverID, "err", err)
	}
	c.serverLinkChanged(ctx, serverID)
	// Its asleep environments' containers stay stopped (ADR 0070).
	c.settleSleep(ctx, serverID)
	if err := c.applyRoutes(ctx, serverID); err != nil {
		c.log.Error("server reconnected: apply routes", "server", serverID, "err", err)
	}
	c.ensureForwards(ctx, serverID)
	c.runServerTunnel(ctx, serverID, rt)
	if srv, err := c.store.GetServer(ctx, serverID); err == nil {
		c.syncServerRecords(ctx, srv)
	}
	c.kickDomains()
	c.backupSched.Kick()
	c.followServer(ctx, serverID)
	c.kickJobs()
	c.scans.Kick() // a builder, or a live CI image to pin, may be back (ADR 0074)
	c.builders.Configure(ctx, serverID)
	c.builders.Warm(ctx, serverID)
	c.resumeMoves(ctx, false)
	c.resumeServerDrains(ctx)
}

func (c *Core) publishServer(ctx context.Context, serverID int64) {
	srv, ok, err := c.serverByID(ctx, serverID)
	if err != nil || !ok {
		return
	}
	c.bus.publish(busEvent{ev: apitypes.Event{Type: apitypes.EventServer, Server: &srv}})
}

func isOffline(err error) bool {
	return errors.Is(err, remote.ErrOffline) || errors.Is(err, remote.ErrIncompatible) || CodeOf(err) == apitypes.CodeServerOffline
}

func (c *Core) nodeErr(serverID int64, err error) error {
	if err == nil || CodeOf(err) == apitypes.CodeServerOffline || !isOffline(err) {
		return err
	}
	_, err = c.runtimeFor(serverID)
	if err == nil {
		err = errf(apitypes.CodeServerOffline, "the server went offline; try again when it is back")
	}
	return err
}
