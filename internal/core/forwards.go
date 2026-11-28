package core

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Forwarding (ADR 0063). A server a service moved away from keeps the
// service's old host port in server_forwards and listens on it
// (node.Proxy.Forward). Its Caddy keeps routing the service's domains to
// that port, so requests that still reach it (DNS caches, records Dock
// doesn't manage, Cloudflare catching up) work: each connection is
// piped to the service's container on the server it is on now
// (node.Containers.Dial).
//
// A move's hold waits here too, not in Caddy. Before a service's
// container stops, the source listens on a fresh port for it
// (holdFreshPort) and its route points there (ADR 0091: a file, no
// reload), so no request meets the dying container, whose port Docker's
// proxy still accepts on and resets. Its connections wait for the hold
// to end (waitHold), as do those of a forward on the target when the
// environment moves back to a server that was forwarding it. The switch
// turns the hold's listener into the forward, so nothing there changes;
// a rollback points the route back at the started container before it
// closes the listener. When no fresh port can be had, the source listens
// on the service's own port once its container freed it (holdPort), as
// before ADR 0091.
//
// Listeners exist while their server is connected: ensureForwards opens
// them at start, after a switch and when a server reconnects, and closes
// those whose rows went. No polling: a connection costs one lookup.

// forwardState is the open listeners, by server and port.
type forwardState struct {
	mu   sync.Mutex
	open map[forwardKey]net.Listener
	// holdMu guards holding. It is its own lock, taken after mu or alone,
	// never before it: host port allocation reads holding inside a write
	// transaction, and mu is held across a node's forward-listen call.
	holdMu sync.Mutex
	// holding are the ports of a move's hold that have no forward row
	// (yet): the service each one's connections are for. They are taken
	// for allocation (allocateHostPort) from the moment one is picked.
	holding map[forwardKey]int64
	// taken are host ports a container failed to bind: something Dock
	// doesn't track listens there (takenPort). Kept until the daemon
	// stops; at most the configured range per server.
	taken map[forwardKey]bool
}

type forwardKey struct {
	server, port int64
}

func newForwardState() forwardState {
	return forwardState{open: map[forwardKey]net.Listener{}, holding: map[forwardKey]int64{}, taken: map[forwardKey]bool{}}
}

// ensureForwards opens a listener for each of a server's forwards (and
// ports a hold listens on) that has none, and closes the ones without a
// row or hold. A server that is offline is left alone; its reconnect
// calls it again.
func (c *Core) ensureForwards(ctx context.Context, serverID int64) {
	rt := c.connected(serverID)
	if rt == nil {
		return
	}
	// The rows are read under mu: a list read before another call closed
	// a deleted forward's listener would open it again.
	c.fwd.mu.Lock()
	defer c.fwd.mu.Unlock()
	rows, err := c.store.ListServerForwards(ctx, serverID)
	if err != nil {
		c.log.Error("list forwards", "server", serverID, "err", err)
		return
	}
	want := map[int64]int64{} // port: the service its connections are for
	for _, r := range rows {
		want[r.HostPort] = r.ServiceID
	}
	c.fwd.holdMu.Lock()
	for k, id := range c.fwd.holding {
		if k.server == serverID {
			want[k.port] = id
		}
	}
	c.fwd.holdMu.Unlock()
	for k, ln := range c.fwd.open {
		if _, ok := want[k.port]; k.server == serverID && !ok {
			_ = ln.Close()
			delete(c.fwd.open, k)
		}
	}
	for port, svcID := range want {
		k := forwardKey{serverID, port}
		if _, ok := c.fwd.open[k]; ok {
			continue
		}
		ln, err := rt.Forward(ctx, int(port))
		if err != nil {
			c.log.Error("forward a moved service's port", "server", serverID, "port", port, "err", c.nodeErr(serverID, err))
			continue
		}
		c.fwd.open[k] = ln
		c.goCounted("serving a forwarded port", func() { c.serveForward(k, ln, svcID) })
	}
}

// closeDeletedForwards closes the listeners whose rows a deletion took
// (an environment or project that once moved away, ADR 0078 and 0103):
// each server with one open is brought in line with its rows. Left open,
// a listener holds a port the store reads as free, and every release
// handed that port fails to bind it.
func (c *Core) closeDeletedForwards(ctx context.Context) {
	c.fwd.mu.Lock()
	servers := map[int64]bool{}
	for k := range c.fwd.open {
		servers[k.server] = true
	}
	c.fwd.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(servers)) {
		c.ensureForwards(ctx, id)
	}
}

// closeForwards closes every listener of a server (it is being removed).
func (c *Core) closeForwards(serverID int64) {
	c.fwd.mu.Lock()
	defer c.fwd.mu.Unlock()
	for k, ln := range c.fwd.open {
		if k.server == serverID {
			_ = ln.Close()
			delete(c.fwd.open, k)
		}
	}
}

// serveForward accepts a listener's connections, for service svcID,
// until it closes. A remote listener ends when the link drops; the
// reconnect opens a new one. The service is the one its forward row or
// hold had when it opened: a port's service never changes while it
// listens, and a switch ends the target's forward rows while connections
// accepted before it still wait in the hold.
func (c *Core) serveForward(k forwardKey, ln net.Listener, svcID int64) {
	stop := context.AfterFunc(c.ctx, func() { _ = ln.Close() })
	defer stop()
	defer func() {
		// Whatever ended it, the server stops listening: a port nobody
		// accepts from would take connections and leave them waiting.
		_ = ln.Close()
		c.fwd.mu.Lock()
		if c.fwd.open[k] == ln {
			delete(c.fwd.open, k)
		}
		c.fwd.mu.Unlock()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) && c.ctx.Err() == nil {
				c.log.Warn("forwarded port stopped accepting", "server", k.server, "port", k.port, "err", err)
			}
			return
		}
		c.wg.Go(func() { c.forwardConn(k, conn, svcID) })
	}
}

// forwardConn pipes one connection to service svcID's active container,
// wherever it is now, once no move holds the service.
func (c *Core) forwardConn(k forwardKey, in net.Conn, svcID int64) {
	// Recovered here, not by a helper around it: one closure per
	// connection is enough. The connection is closed first.
	defer recovered(c.log, "forwarding a connection")
	defer func() { _ = in.Close() }()
	c.waitHold(svcID)
	ctx, cancel := context.WithTimeout(c.ctx, dialTimeout)
	defer cancel()
	out, err := c.dialServiceID(ctx, svcID)
	if err != nil {
		c.log.Warn("forward a connection", "server", k.server, "port", k.port, "err", err)
		return
	}
	defer func() { _ = out.Close() }()
	stop := context.AfterFunc(c.ctx, func() { _, _ = in.Close(), out.Close() })
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(out, in)
		closeWrite(out)
	}()
	_, _ = io.Copy(in, out)
	closeWrite(in)
	<-done
}

// dialTimeout bounds connecting a forwarded connection.
const dialTimeout = 10 * time.Second

// dialServiceID connects to a service's active container, wherever it
// is, for a forwarded connection: a remote server counts it against its
// forwarded connections, apart from the data panel's dials.
func (c *Core) dialServiceID(ctx context.Context, svcID int64) (net.Conn, error) {
	svc, err := c.store.GetService(ctx, svcID)
	if err != nil {
		return nil, err
	}
	env, err := c.store.GetEnvironment(ctx, svc.EnvironmentID)
	if err != nil {
		return nil, err
	}
	rel, err := c.store.GetActiveRelease(ctx, svc.ID)
	if err != nil {
		return nil, err
	}
	cfg, err := c.openConfig(rel)
	if err != nil {
		return nil, err
	}
	rt, err := c.runtimeFor(env.ServerID)
	if err != nil {
		return nil, err
	}
	conn, err := rt.Dial(ctx, node.DialRequest{ContainerID: rel.ContainerID, Port: cfg.Port, Forwarded: true})
	return conn, c.nodeErr(env.ServerID, err)
}

// waitHold blocks while a move holds a service's requests, for at most
// node.HoldFor, as long as Caddy's retries of a held route wait: one
// timer per waiting connection, only during a hold.
func (c *Core) waitHold(svcID int64) {
	var timeout <-chan time.Time
	for {
		c.moves.mu.Lock()
		held, changed := c.moves.held[svcID], c.moves.holdEnded
		c.moves.mu.Unlock()
		if !held {
			return
		}
		if timeout == nil {
			t := time.NewTimer(node.HoldFor)
			defer t.Stop()
			timeout = t.C
		}
		select {
		case <-changed:
		case <-timeout:
			return
		case <-c.ctx.Done():
			return
		}
	}
}

// holdFreshPort listens on a fresh host port of a server for a service
// of a move about to enter its hold, before its container stops: its
// route points there while the hold lasts (applyRoutesLocked), and the
// switch keeps it as the service's forward. The port is taken from the
// host port range in a write transaction, as releases' ports are, so the
// two never collide.
func (c *Core) holdFreshPort(ctx context.Context, serverID, svcID int64) (int64, error) {
	rt := c.connected(serverID)
	if rt == nil {
		return 0, errf(apitypes.CodeServerOffline, "server %d is offline", serverID)
	}
	var port int64
	err := c.store.Tx(ctx, func(q *store.Queries) error {
		p, err := c.allocateHostPort(ctx, q, serverID)
		if err != nil {
			return err
		}
		port = p
		c.fwd.holdMu.Lock()
		c.fwd.holding[forwardKey{serverID, p}] = svcID
		c.fwd.holdMu.Unlock()
		return nil
	})
	if err != nil {
		return 0, err
	}
	k := forwardKey{serverID, port}
	ln, err := rt.Forward(ctx, int(port))
	if err != nil {
		c.fwd.holdMu.Lock()
		delete(c.fwd.holding, k)
		c.fwd.holdMu.Unlock()
		return 0, c.nodeErr(serverID, err)
	}
	c.fwd.mu.Lock()
	c.fwd.open[k] = ln
	c.fwd.mu.Unlock()
	c.goCounted("serving a forwarded port", func() { c.serveForward(k, ln, svcID) })
	return port, nil
}

// holdPort listens on a server's port for a service of a move in its
// hold, once the service's container there stopped and freed it: the
// hold of a service that got no fresh port. When that fails too, Caddy's
// retries still hold the requests for a while.
func (c *Core) holdPort(ctx context.Context, serverID, port, svcID int64) {
	rt := c.connected(serverID)
	if rt == nil {
		return
	}
	k := forwardKey{serverID, port}
	c.fwd.mu.Lock()
	defer c.fwd.mu.Unlock()
	if _, ok := c.fwd.open[k]; ok {
		return
	}
	ln, err := rt.Forward(ctx, int(port))
	if err != nil {
		c.log.Warn("hold a moving service's port", "server", serverID, "port", port, "err", c.nodeErr(serverID, err))
		return
	}
	c.fwd.open[k] = ln
	c.fwd.holdMu.Lock()
	c.fwd.holding[k] = svcID
	c.fwd.holdMu.Unlock()
	c.goCounted("serving a forwarded port", func() { c.serveForward(k, ln, svcID) })
}

// holdPorts are the ports a server holds for services in a move's hold,
// by service.
func (c *Core) holdPorts(serverID int64) map[int64]int64 {
	c.fwd.holdMu.Lock()
	defer c.fwd.holdMu.Unlock()
	out := map[int64]int64{}
	for k, id := range c.fwd.holding {
		if k.server == serverID {
			out[id] = k.port
		}
	}
	return out
}

// heldPortsOn are the ports of a server that holds have taken, and those
// found taken by something else (takenPort), for host port allocation.
func (c *Core) heldPortsOn(serverID int64) []int64 {
	c.fwd.holdMu.Lock()
	defer c.fwd.holdMu.Unlock()
	var out []int64
	for k := range c.fwd.holding {
		if k.server == serverID {
			out = append(out, k.port)
		}
	}
	for k := range c.fwd.taken {
		if k.server == serverID {
			out = append(out, k.port)
		}
	}
	return out
}

// takenPort remembers a host port of a server that a container could not
// bind, so allocation passes it over from now on.
func (c *Core) takenPort(serverID, port int64) {
	c.fwd.holdMu.Lock()
	defer c.fwd.holdMu.Unlock()
	c.fwd.taken[forwardKey{serverID, port}] = true
}

// endPortHolds forgets the ports a server holds for services, those
// closing selects (all when it is nil) closing their listeners too. After
// a switch their listeners stay, as forwards (closing returns false); a
// rollback closes them.
func (c *Core) endPortHolds(serverID int64, svcIDs []int64, closing func(svcID, port int64) bool) {
	c.fwd.mu.Lock()
	defer c.fwd.mu.Unlock()
	c.fwd.holdMu.Lock()
	defer c.fwd.holdMu.Unlock()
	for k, id := range c.fwd.holding {
		if k.server != serverID || !slices.Contains(svcIDs, id) {
			continue
		}
		if closing != nil && !closing(id, k.port) {
			continue
		}
		delete(c.fwd.holding, k)
		if ln, ok := c.fwd.open[k]; ok && closing != nil {
			_ = ln.Close()
			delete(c.fwd.open, k)
		}
	}
}

// closeWrite half-closes a connection that can, or closes it.
func closeWrite(conn net.Conn) {
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = conn.Close()
}
