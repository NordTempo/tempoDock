package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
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

type forwardState struct {
	mu   sync.Mutex
	open map[forwardKey]net.Listener

	holdMu sync.Mutex

	holding map[forwardKey]int64

	taken map[forwardKey]bool

	// stale are the ports a move held that a server's routes may still
	// point at: they pass requests on until its routes are written.
	stale map[forwardKey]int64
}

type forwardKey struct {
	server, port int64
}

func newForwardState() forwardState {
	return forwardState{open: map[forwardKey]net.Listener{}, holding: map[forwardKey]int64{}, taken: map[forwardKey]bool{}, stale: map[forwardKey]int64{}}
}

func (c *Core) ensureForwards(ctx context.Context, serverID int64) {
	rt := c.connected(serverID)
	if rt == nil {
		return
	}

	c.fwd.mu.Lock()
	defer c.fwd.mu.Unlock()
	rows, err := c.store.ListServerForwards(ctx, serverID)
	if err != nil {
		c.log.Error("list forwards", "server", serverID, "err", err)
		return
	}
	want := map[int64]int64{}
	for _, r := range rows {
		want[r.HostPort] = r.ServiceID
	}
	c.fwd.holdMu.Lock()
	for k, id := range c.fwd.holding {
		if k.server == serverID {
			want[k.port] = id
		}
	}
	for k, id := range c.fwd.stale {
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

func (c *Core) serveForward(k forwardKey, ln net.Listener, svcID int64) {
	stop := context.AfterFunc(c.ctx, func() { _ = ln.Close() })
	defer stop()
	defer func() {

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

func (c *Core) forwardConn(k forwardKey, in net.Conn, svcID int64) {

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

const dialTimeout = 10 * time.Second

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
	for k := range c.fwd.stale {
		if k.server == serverID {
			out = append(out, k.port)
		}
	}
	return out
}

func (c *Core) takenPort(serverID, port int64) {
	c.fwd.holdMu.Lock()
	defer c.fwd.holdMu.Unlock()
	c.fwd.taken[forwardKey{serverID, port}] = true
}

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

// staleHolds ends the holds of services' ports on a server. The routes
// there may still point at them, so they pass requests on until the next
// time its routes are written (closeStaleHolds). Call it holding the
// server's routeLocks, so that isn't a write that began before.
func (c *Core) staleHolds(serverID int64, svcIDs []int64) {
	c.fwd.holdMu.Lock()
	defer c.fwd.holdMu.Unlock()
	for k, id := range c.fwd.holding {
		if k.server == serverID && slices.Contains(svcIDs, id) {
			delete(c.fwd.holding, k)
			c.fwd.stale[k] = id
		}
	}
}

// closeStaleHolds closes the ports staleHolds left open on a server, once
// its routes are written: they point elsewhere now.
func (c *Core) closeStaleHolds(serverID int64) {
	if !c.hasStaleHolds(serverID) {
		return
	}
	c.fwd.mu.Lock()
	defer c.fwd.mu.Unlock()
	c.fwd.holdMu.Lock()
	defer c.fwd.holdMu.Unlock()
	for k := range c.fwd.stale {
		if k.server != serverID {
			continue
		}
		delete(c.fwd.stale, k)
		if ln, ok := c.fwd.open[k]; ok {
			_ = ln.Close()
			delete(c.fwd.open, k)
		}
	}
}

// hasStaleHolds spares routes written on a server without any the wait for
// fwd.mu, which is held while a port opens on another server.
func (c *Core) hasStaleHolds(serverID int64) bool {
	c.fwd.holdMu.Lock()
	defer c.fwd.holdMu.Unlock()
	for k := range c.fwd.stale {
		if k.server == serverID {
			return true
		}
	}
	return false
}

func closeWrite(conn net.Conn) {
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = conn.Close()
}

// moveDomains follows a moved environment's domains. A service keeps one
// generated domain per server that can serve it (ADR 0063): the one under
// the base domain of the server it is on now, made if it has none there,
// and one under the base of each server that still forwards it; the
// clean-up removes any other (pruneGeneratedDomains). On a tunnel
// target, one it kept gets a record to the tunnel (routeGeneratedDomains),
// and one it makes gets it from GenerateDomain. The other domains
// that Dock doesn't route through Cloudflare are listed with the DNS
// records they need now.
func (c *Core) moveDomains(ctx context.Context, es envScope, from, to store.Server) ([]string, error) {
	doms, err := c.store.ListEnvironmentDomains(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	svcs, err := c.store.ListServices(ctx, es.env.ID)
	if err != nil {
		return nil, err
	}
	fromBase, toIng := c.ingressOf(from).baseDomain, c.ingressOf(to)
	toBase := toIng.baseDomain
	a := System.InOrg(es.project.OrgID)

	paths, err := c.store.ListProjectDomainPaths(ctx, es.project.ID)
	if err != nil {
		return nil, err
	}
	uses, hasTo := map[int64]bool{}, map[int64]bool{}
	for _, d := range doms {
		if d.Generated {
			uses[d.ServiceID] = true
			hasTo[d.ServiceID] = hasTo[d.ServiceID] || underBase(d.Hostname, toBase)
		}
	}
	var notes, dns []string
	if toIng.mode == apitypes.IngressCloudflareTunnel {

		if _, err := c.routeGeneratedDomains(ctx, to); err != nil {
			return nil, err
		}
	}
	for _, svc := range svcs {
		if svc.ArchivedAt != nil || !uses[svc.ID] {
			continue
		}
		var made string
		switch {
		case hasTo[svc.ID]:
		case toBase == "":
			made = fmt.Sprintf("server %s has no base domain, so %s got no generated domain there", to.Name, svc.Name)
		default:
			ref := ServiceRef{es.project.Name, es.env.Name, svc.Name}
			if ch, err := c.GenerateDomain(ctx, a, ref); err != nil {
				made = fmt.Sprintf("%s's generated domain on %s couldn't be made: %v", svc.Name, to.Name, err)
			} else {
				made = fmt.Sprintf("%s serves %s's generated domain %s", to.Name, svc.Name, ch.Domain.Hostname)
			}
		}
		if err := c.copyGeneratedPaths(ctx, svc.ID, toBase, paths); err != nil {
			return nil, err
		}
		pruned, err := c.pruneGeneratedDomains(ctx, es, svc)
		if err != nil {
			return nil, err
		}
		notes = append(notes, pruned...)
		if made != "" {
			notes = append(notes, made)
		}
	}
	if len(paths) > 0 {
		if err := c.applyRoutes(ctx, to.ID); err != nil {
			c.log.Warn("apply the routes of paths after a move", "server", to.ID, "err", err)
		}
	}
	for _, d := range doms {
		if d.Generated {
			if fromBase != toBase && underBase(d.Hostname, fromBase) {
				notes = append(notes, fmt.Sprintf("generated domain %s works while server %s forwards it", d.Hostname, from.Name))
			}
			continue
		}
		if _, err := c.store.GetCloudflareRecord(ctx, d.Hostname); err == nil {
			continue
		} else if !store.IsNotFound(err) {
			return nil, err
		}
		dns = append(dns, d.Hostname)
	}
	if len(dns) > 0 {
		var records []string
		if toIng.mode == apitypes.IngressCloudflareTunnel {
			if toIng.tunnel != "" {
				records = append(records, "CNAME "+toIng.tunnel)
			}
		} else {
			for _, ip := range toIng.publicIPs {
				records = append(records, ipRecordType(ip)+" "+ip)
			}
		}
		where := "server " + to.Name
		if len(records) > 0 {
			where = strings.Join(records, " or ")
		}
		notes = append(notes, fmt.Sprintf("point the DNS of %s at %s: until then server %s forwards them, so they keep working while it is there", strings.Join(dns, ", "), where, from.Name))
	}
	return notes, nil
}

// copyGeneratedPaths gives a service's generated domain under base the
// paths its other generated ones have among paths.
func (c *Core) copyGeneratedPaths(ctx context.Context, serviceID int64, base string, paths []store.ListProjectDomainPathsRow) error {
	doms, err := c.store.ListDomainsByService(ctx, serviceID)
	if err != nil {
		return err
	}
	generated := func(host string) (store.Domain, bool) {
		i := slices.IndexFunc(doms, func(d store.Domain) bool { return d.Generated && d.Hostname == host })
		if i < 0 {
			return store.Domain{}, false
		}
		return doms[i], true
	}
	for _, to := range doms {
		if !to.Generated || !underBase(to.Hostname, base) {
			continue
		}
		for _, p := range paths {
			if from, ok := generated(p.Hostname); !ok || from.ID == to.ID {
				continue
			}
			if err := c.store.SaveDomainPath(ctx, store.SaveDomainPathParams{DomainID: to.ID, Path: p.Path, ServiceID: p.ServiceID, StripPrefix: p.StripPrefix, CreatedAt: now()}); err != nil {
				return err
			}
		}
	}
	return nil
}

func underBase(host, base string) bool {
	label, ok := strings.CutSuffix(host, "."+base)

	return base != "" && ok && label != "" && !strings.Contains(label, ".")
}

// pruneGeneratedDomains removes a service's generated domains that no
// server serves any more: the ones under neither the base domain of the
// server its environment is on, nor that of a server still forwarding it
// (ADR 0063). It returns what it removed, as notes.
func (c *Core) pruneGeneratedDomains(ctx context.Context, es envScope, svc store.Service) ([]string, error) {
	doms, err := c.store.ListDomainsByService(ctx, svc.ID)
	if err != nil {
		return nil, err
	}
	ids, err := c.store.ListServiceForwardServers(ctx, svc.ID)
	if err != nil {
		return nil, err
	}
	var bases []string
	for _, id := range append(ids, es.env.ServerID) {
		srv, err := c.store.GetServer(ctx, id)
		if err != nil {
			return nil, err
		}
		bases = append(bases, c.ingressOf(srv).baseDomain)
	}
	var notes []string
	for _, d := range doms {
		if !d.Generated || slices.ContainsFunc(bases, func(b string) bool { return underBase(d.Hostname, b) }) {
			continue
		}
		ref := ServiceRef{es.project.Name, es.env.Name, svc.Name}
		if err := c.RemoveDomain(ctx, System.InOrg(es.project.OrgID), ref, d.Hostname); err != nil {
			notes = append(notes, fmt.Sprintf("generated domain %s, which no server serves any more, couldn't be removed: %v", d.Hostname, err))
			continue
		}
		notes = append(notes, fmt.Sprintf("removed generated domain %s: no server serves it any more", d.Hostname))
	}
	return notes, nil
}

// A move's fence (ADR 0063): nothing of what moves runs on its source once
// the last copy begins.

// clearSource leaves only the active releases of what parts move running on
// their source: a release that was replaced finishes its requests first, and
// one that failed or was stopped but still runs is stopped. It fails when
// something keeps running, before the move stopped anything; what Dock
// can't stop makes it fail before it stops leftovers either.
func (c *Core) clearSource(ctx context.Context, parts []movePart) error {
	src, _, err := c.moveRuntimes(parts[0].m)
	if err != nil {
		return err
	}
	if err := c.awaitReplaced(ctx, servicesOf(parts)); err != nil {
		return err
	}
	left := make([][]node.HostContainer, len(parts))
	for i, p := range parts {
		if left[i], err = c.leftOnSource(ctx, p, src, activeRuns); err != nil {
			return p.named(parts, err)
		}
	}
	ended, err := c.endedReleases(ctx, slices.Concat(left...))
	if err != nil {
		return err
	}
	for i, p := range parts {
		unowned := slices.DeleteFunc(slices.Clone(left[i]), func(ct node.HostContainer) bool {
			service, ok := ended[ct.Labels.Release]
			return ok && service == ct.Labels.Service
		})
		if err := stillRuns(p, unowned); err != nil {
			return p.named(parts, err)
		}
	}
	for i, p := range parts {
		if len(left[i]) == 0 {
			continue
		}
		if err := c.stopLeftovers(ctx, p, src, left[i]); err != nil {
			return p.named(parts, err)
		}
		if err := c.nothingElseRuns(ctx, p, src, activeRuns); err != nil {
			return p.named(parts, err)
		}
	}
	return nil
}

// endedReleases maps the releases of ctrs that stopLeftovers can stop to
// their services, as labels name both: those that ended, and a stopped
// service's active one.
func (c *Core) endedReleases(ctx context.Context, ctrs []node.HostContainer) (map[string]string, error) {
	if len(ctrs) == 0 {
		return nil, nil
	}
	var ids []int64
	for _, ct := range ctrs {
		if id, err := strconv.ParseInt(ct.Labels.Release, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	rels, err := c.store.ListReleasesByIDs(ctx, uniq(ids))
	if err != nil {
		return nil, err
	}
	stoppable := []apitypes.ReleaseStatus{apitypes.ReleaseActive, apitypes.ReleaseFailed, apitypes.ReleaseSuperseded}
	out := map[string]string{}
	for _, rel := range rels {
		if slices.Contains(stoppable, apitypes.ReleaseStatus(rel.Status)) {
			out[strconv.FormatInt(rel.ID, 10)] = strconv.FormatInt(rel.ServiceID, 10)
		}
	}
	return out, nil
}

// stopLeftovers stops left, what runs of p's environment on its source next
// to the active releases of its running services.
func (c *Core) stopLeftovers(ctx context.Context, p movePart, src node.Runtime, left []node.HostContainer) error {
	// Archived ones too: they don't move, but may still be stopping.
	all, err := c.store.ListServices(ctx, p.es.env.ID)
	if err != nil {
		return err
	}
	for _, svc := range all {
		id := strconv.FormatInt(svc.ID, 10)
		if !slices.ContainsFunc(left, func(ct node.HostContainer) bool { return ct.Labels.Service == id }) {
			continue
		}
		var active int64
		if i := slices.IndexFunc(p.svcs, func(s movingService) bool { return s.ss.svc.ID == svc.ID && s.rel != nil }); i >= 0 {
			active = p.svcs[i].rel.ID
		}
		ss := svcScope{p.es, svc}
		if err := c.removeLeftovers(ctx, ss, src, active); err != nil {
			return fmt.Errorf("stop what else runs of %s: %w", svc.Name, c.nodeErr(p.m.FromServerID, err))
		}
		if active != 0 && svc.StoppedAt != nil {
			if err := c.removeReleaseContainers(ctx, ss, active, keepData); err != nil {
				return fmt.Errorf("stop %s: %w", svc.Name, c.nodeErr(p.m.FromServerID, err))
			}
		}
	}
	return nil
}

// awaitReplaced waits, at most moveRunsWait, until the deploys that put
// releases of svcs live have stopped the ones before them.
func (c *Core) awaitReplaced(ctx context.Context, svcs []movingService) error {
	timeout := time.After(moveRunsWait)
	ids := serviceIDs(svcs)
	going := c.deploys.going()
	if len(going) == 0 {
		return nil
	}
	rels, err := c.store.ListReleasesByIDs(ctx, going)
	if err != nil {
		return err
	}
	for _, rel := range rels {
		live := rel.Status == string(apitypes.ReleaseActive) || rel.Status == string(apitypes.ReleaseSuperseded)
		run := c.deploys.get(rel.ID)
		if !live || run == nil || !slices.Contains(ids, rel.ServiceID) {
			continue
		}
		select {
		case <-run.done:
		case <-timeout:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// mayRun is what of a moving environment may run on its source: while it
// serves, its active releases and commands; once no command runs, its
// active releases; once it stopped, nothing.
type mayRun int

const (
	nothingRuns mayRun = iota
	activeServes
	activeRuns
)

// nothingElseRuns fails when a container of p's environment that may not
// run on its source does, or may start again by itself.
func (c *Core) nothingElseRuns(ctx context.Context, p movePart, src node.Runtime, may mayRun) error {
	left, err := c.leftOnSource(ctx, p, src, may)
	if err != nil {
		return err
	}
	return stillRuns(p, left)
}

// leftOnSource lists the containers nothingElseRuns fails for: services'
// and, unless commands may run, those of a release's commands. Those of
// services that stay, when only p's services move, are none of them.
func (c *Core) leftOnSource(ctx context.Context, p movePart, src node.Runtime, may mayRun) ([]node.HostContainer, error) {
	ctrs, err := c.sourceContainers(ctx, p.m.FromServerID, src)
	if err != nil {
		return nil, c.nodeErr(p.m.FromServerID, err)
	}
	active := map[string]bool{}
	for _, s := range p.svcs {
		if may != nothingRuns && s.runs() {
			active[strconv.FormatInt(s.rel.ID, 10)] = true
		}
	}
	want := node.Labels{ControlPlane: c.install, Project: strconv.FormatInt(p.es.project.ID, 10), Environment: strconv.FormatInt(p.es.env.ID, 10)}
	stays := func(id string) bool {
		return p.m.ToEnvironmentID != nil && !slices.ContainsFunc(p.svcs, func(s movingService) bool { return strconv.FormatInt(s.ss.svc.ID, 10) == id })
	}
	ended := []node.ContainerState{node.StateExited, node.StateCreated, node.StateDead, node.StateRemoving}
	return slices.DeleteFunc(ctrs, func(ct node.HostContainer) bool {
		if slices.Contains(ended, node.ContainerState(ct.State)) || !ct.Managed || !ct.Labels.Matches(want) || stays(ct.Labels.Service) {
			return true
		}
		if ct.Role == node.RoleJob {
			return may == activeRuns || ct.Labels.Release == ""
		}
		return ct.Role != "" || active[ct.Labels.Release]
	}), nil
}

// sourceContainers lists the containers on a server. One whose dock can't
// list them all (AllContainersProtocol) lists only the services'.
func (c *Core) sourceContainers(ctx context.Context, serverID int64, src node.Runtime) ([]node.HostContainer, error) {
	if serverID == c.localID || c.nodes.State(serverID).Hello.Protocol >= remote.AllContainersProtocol {
		return src.AllContainers(ctx)
	}
	ctrs, err := src.List(ctx)
	out := make([]node.HostContainer, len(ctrs))
	for i, ct := range ctrs {
		out[i] = node.HostContainer{ID: ct.ID, Name: ct.Name, State: string(ct.State), Managed: true, Labels: ct.Labels}
	}
	return out, err
}

// stillRuns is the error for what runs of p on its source but shouldn't,
// nil for none.
func stillRuns(p movePart, left []node.HostContainer) error {
	if len(left) == 0 {
		return nil
	}
	names := make([]string, len(left))
	for i, ct := range left {
		names[i] = ct.Name
	}
	list := strings.Join(names, " ")
	return fmt.Errorf("%s still runs on the server %s moves from, and what it writes during the last copy would be lost; remove it there with `docker rm -f %s`, then move again", list, p.es, list)
}

// awaitCommands waits until no command of the moving environments runs on
// their source, at most moveRunsWait. A canceled one's container may take
// moveRemovalWait to go: one that is there after that fails it.
func (c *Core) awaitCommands(ctx context.Context, parts []movePart, src node.Runtime) error {
	timeout := time.Now().Add(moveRunsWait)
	return c.atOnce(ctx, parts, "waiting for the commands of a moving environment", func(ctx context.Context, p *movePart) error {
		// An archived service's commands may still run.
		all, err := c.store.ListServices(ctx, p.es.env.ID)
		if err != nil {
			return err
		}
		if p.m.ToEnvironmentID != nil {
			all = nil
			for _, s := range p.svcs {
				all = append(all, s.ss.svc)
			}
		}
		for c.runningRuns(all) > 0 {
			if time.Now().After(timeout) {
				return fmt.Errorf("a command still runs in %s after %s; move once it ended", p.es, moveRunsWait)
			}
			if err := moveWait(ctx, time.Second); err != nil {
				return err
			}
		}
		for gone := time.Now().Add(moveRemovalWait); ; {
			left, err := c.leftOnSource(ctx, *p, src, activeServes)
			if err != nil {
				return err
			}
			if len(left) == 0 || time.Now().After(gone) {
				return stillRuns(*p, left)
			}
			if err := moveWait(ctx, min(time.Second, moveRemovalWait)); err != nil {
				return err
			}
		}
	})
}

// moveWait waits for d, or fails when ctx ends first.
func moveWait(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Core) runningRuns(svcs []store.Service) int {
	c.runs.mu.Lock()
	defer c.runs.mu.Unlock()
	n := 0
	for _, svc := range svcs {
		n += c.runs.running[svc.ID]
	}
	return n
}

const moveRunsWait = 5 * time.Minute

var (
	moveDrain       = time.Second
	moveRemovalWait = 30 * time.Second
)

// moveStop starts the hold, the fence after which nothing writes to the
// source: new commands are refused (moveHolds), the ones running end
// first (awaitCommands), the routes of services with domains point at fresh ports the
// source listens on, where their requests wait for the switch
// (holdFreshPort, ADR 0091), and every service stops cleanly on the
// source once the requests sent before that finished (moveDrain),
// stateless ones first so no request is in flight when the databases
// stop. A service that got no fresh port has its own port listened on
// once it stopped (holdPort). It fails when anything of the environments
// still runs there after that.
func (c *Core) moveStop(ctx context.Context, parts []movePart) error {
	src, _, err := c.moveRuntimes(parts[0].m)
	if err != nil {
		return err
	}

	if err := c.awaitCommands(ctx, parts, src); err != nil {
		return err
	}

	fresh := false
	for i := range parts {
		if err := parts[i].named(parts, c.holdPart(ctx, &parts[i])); err != nil {
			return err
		}
		fresh = fresh || len(parts[i].fresh) > 0
	}
	if fresh {
		if err := moveWait(ctx, moveDrain); err != nil {
			return err
		}
	}

	databases, rest := databasesFirst(parts)
	if err := c.atOnce(ctx, rest, "stopping a moving environment", c.stopPart); err != nil {
		return err
	}
	if err := c.atOnce(ctx, databases, "stopping a moving shared database", c.stopPart); err != nil {
		return err
	}
	return c.atOnce(ctx, parts, "checking that a moving environment stopped", func(ctx context.Context, p *movePart) error {
		return c.nothingElseRuns(ctx, *p, src, nothingRuns)
	})
}

// holdPart starts the hold of an environment's requests.
func (c *Core) holdPart(ctx context.Context, p *movePart) error {
	m := p.m
	var err error
	if p.routed, err = c.routedServices(ctx, p.es); err != nil {
		return err
	}
	p.fresh = map[int64]bool{}
	for _, s := range p.svcs {
		if !s.runs() || !p.routed[s.ss.svc.ID] || s.rel.HostPort == 0 {
			continue
		}
		if _, err := c.holdFreshPort(ctx, m.FromServerID, s.ss.svc.ID); err != nil {
			c.log.Warn("hold a moving service on a fresh port; it waits on its own port once stopped", "move", m.ID, "service", s.ss.svc.ID, "err", err)
			continue
		}
		p.fresh[s.ss.svc.ID] = true
	}
	c.hold(p.svcs, true)
	if err := c.applyRoutes(ctx, m.FromServerID); err != nil {
		c.log.Warn("hold a moving environment's routes", "move", m.ID, "err", err)
	}
	return c.store.SetEnvironmentMoveDowntime(ctx, store.SetEnvironmentMoveDowntimeParams{DowntimeFrom: new(now()), ID: m.ID})
}

func (c *Core) stopPart(ctx context.Context, p *movePart) error {
	for _, stateful := range []bool{false, true} {
		var wg sync.WaitGroup
		errs := make([]error, len(p.svcs))
		for i := range p.svcs {
			s := &p.svcs[i]
			if s.stateful() != stateful || !s.runs() {
				continue
			}
			goErr(&wg, c.log, "stopping a moving service", &errs[i], func() error {
				if err := c.removeReleaseContainers(ctx, s.ss, s.rel.ID, keepData); err != nil {
					return fmt.Errorf("stop %s: %w", s.ss.svc.Name, c.nodeErr(p.m.FromServerID, err))
				}

				if p.routed[s.ss.svc.ID] && s.rel.HostPort > 0 && !p.fresh[s.ss.svc.ID] {
					c.holdPort(ctx, p.m.FromServerID, s.rel.HostPort, s.ss.svc.ID)
				}
				c.setStatus(s.ss, apitypes.ServiceStatus{State: apitypes.ServiceStopped})
				c.setMoveService(ctx, p.es, p.m, s, "stopped", "", s.row.CopiedBytes, "")
				return nil
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	return nil
}
