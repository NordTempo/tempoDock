package core

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Placement (ADR 0015): every environment has a kind, servers accept kinds,
// and a project keeps all its environments of one kind on one server. The
// first environment of a kind picks that server; later ones follow it.

func defaultKind(name string) apitypes.EnvironmentKind {
	if name == "production" {
		return apitypes.KindProduction
	}
	return apitypes.KindNonProduction
}

func validKind(k apitypes.EnvironmentKind) bool {
	return k == apitypes.KindProduction || k == apitypes.KindNonProduction
}

func kindWords(k apitypes.EnvironmentKind) string {
	return strings.ReplaceAll(string(k), "_", "-")
}

func acceptsKind(s store.Server, k apitypes.EnvironmentKind) bool {
	if k == apitypes.KindProduction {
		return s.AcceptsProduction
	}
	return s.AcceptsNonProduction
}

type serverLoad struct {
	server   store.Server
	online   bool
	reserved int64
	projects int
}

func (l serverLoad) free() int64 { return l.server.MemoryBytes - l.reserved }

func pickServer(kind apitypes.EnvironmentKind, loads []serverLoad) (serverLoad, error) {
	var best *serverLoad
	for i := range loads {
		l := &loads[i]
		if !l.online || l.server.DisabledForPlacement || !acceptsKind(l.server, kind) {
			continue
		}
		if best == nil || better(*l, *best) {
			best = l
		}
	}
	if best != nil {
		return *best, nil
	}
	return serverLoad{}, noServerError(kind, loads)
}

func better(a, b serverLoad) bool {
	if c := cmp.Compare(a.free(), b.free()); c != 0 {
		return c > 0
	}
	if a.projects != b.projects {
		return a.projects < b.projects
	}
	return a.server.ID < b.server.ID
}

func noServerError(kind apitypes.EnvironmentKind, loads []serverLoad) error {
	disabled, offline := 0, 0
	for _, l := range loads {
		if !acceptsKind(l.server, kind) {
			continue
		}
		switch {
		case l.server.DisabledForPlacement:
			disabled++
		case !l.online:
			offline++
		}
	}
	if disabled+offline == 0 {
		return conflict("no server accepts %s environments; a platform operator has to allow them on one", kindWords(kind))
	}
	var why []string
	if offline > 0 {
		why = append(why, count(offline, "server")+" offline")
	}
	if disabled > 0 {
		why = append(why, count(disabled, "server")+" disabled for placement")
	}
	msg := fmt.Sprintf("no server can take a %s environment now (%s); try again later, or ask a platform operator", kindWords(kind), strings.Join(why, ", "))
	if offline > 0 {
		return errf(apitypes.CodeServerOffline, "%s", msg)
	}
	return conflict("%s", msg)
}

// mayChooseServer refuses a server choice from anyone but an operator:
// with their platform role, or the person's role in their org login, since
// creating an environment needs the org and a platform credential never
// acts in one. The operators' two-factor rule applies either way.
func (c *Core) mayChooseServer(a Actor, server string) error {
	if server == "" || platformCan(c.gateOperator(a.withPlatform(a.userPlatform)).Platform, ServersManage) {
		return nil
	}
	return a.requirePlatform(ServersManage, "choosing an environment's server")
}

func (c *Core) serverLoads(ctx context.Context, q *store.Queries) ([]serverLoad, error) {
	rows, err := q.ListServerLoads(ctx, int64(c.cfg.Defaults.MemoryMB))
	if err != nil {
		return nil, err
	}
	out := make([]serverLoad, len(rows))
	for i, r := range rows {
		out[i] = serverLoad{server: r.Server, online: c.online(r.Server.ID), reserved: r.ReservedMb << 20, projects: int(r.PlacedProjects)}
	}
	return out, nil
}

// chosenServer is the server an operator named for a new environment,
// if it could take it: placement's own rules (it accepts the kind, is
// online and not disabled for placement), except that the project's
// placement for the kind (placed), where automatic placement would put
// it, is always fine.
func chosenServer(kind apitypes.EnvironmentKind, loads []serverLoad, name string, placed int64) (serverLoad, error) {
	i := slices.IndexFunc(loads, func(l serverLoad) bool { return l.server.Name == name })
	if i < 0 {
		return serverLoad{}, notFound("server %q not found; `dock server list` lists them", name)
	}
	l := loads[i]
	switch {
	case l.server.ID == placed:
		return l, nil
	case !acceptsKind(l.server, kind):
		return l, invalid("server %s doesn't accept %s environments; allow them with `dock server update %s --%s`", name, kindWords(kind), name, kindWords(kind))
	case l.server.DisabledForPlacement:
		return l, conflict("server %s is disabled for placement; pick another or enable it with `dock server update %s`", name, name)
	case !l.online:
		return l, errf(apitypes.CodeServerOffline, "server %s is offline; pick another or try again once it is back", name)
	}
	return l, nil
}

// placeEnvironment returns the server a new environment of kind goes to:
// server when an operator chose one (callers check who may), otherwise
// the project's placement for the kind, otherwise the best eligible one.
// Without a placement, the server it returns becomes the placement.
func (c *Core) placeEnvironment(ctx context.Context, q *store.Queries, p store.Project, kind apitypes.EnvironmentKind, server string) (int64, error) {
	pl, err := q.GetPlacement(ctx, store.GetPlacementParams{ProjectID: p.ID, Kind: string(kind)})
	placed := err == nil
	if err != nil && !store.IsNotFound(err) {
		return 0, err
	}
	if placed && server == "" {
		return pl.ServerID, nil
	}
	loads, err := c.serverLoads(ctx, q)
	if err != nil {
		return 0, err
	}
	var to serverLoad
	if server != "" {
		to, err = chosenServer(kind, loads, server, pl.ServerID)
	} else {
		to, err = pickServer(kind, loads)
	}
	if err != nil {
		return 0, err
	}
	if placed {
		return to.server.ID, nil
	}
	err = q.UpsertPlacement(ctx, store.UpsertPlacementParams{ProjectID: p.ID, Kind: string(kind), ServerID: to.server.ID})
	return to.server.ID, err
}

// ListPlacements returns which server a project's environments of each
// kind live on. Operators only, as servers are (seesServers).
func (c *Core) ListPlacements(ctx context.Context, a Actor, project string) ([]apitypes.Placement, error) {
	if err := a.requirePlatform(PlatformView, "reading placements"); err != nil {
		return nil, err
	}
	p, err := c.loadProject(ctx, a.OrgID, project)
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListPlacements(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	names, err := c.serverNames(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Placement, 0, len(rows))
	for _, r := range rows {
		out = append(out, apitypes.Placement{Kind: apitypes.EnvironmentKind(r.Kind), Server: names[r.ServerID], Pinned: r.Pinned})
	}
	return out, nil
}

// PinPlacement puts a project's environments of kind on a server chosen by
// an admin. Only before the project has any of that kind: moving placed
// environments (and their volumes) is a later feature. The server must
// accept the kind; being disabled for placement doesn't stop a pin.
func (c *Core) PinPlacement(ctx context.Context, a Actor, project string, kind apitypes.EnvironmentKind, server string) (apitypes.Placement, error) {
	if err := a.requirePlatform(ServersManage, "pinning a project to a server"); err != nil {
		return apitypes.Placement{}, err
	}
	if !validKind(kind) {
		return apitypes.Placement{}, invalid("kind must be production or non_production")
	}
	p, err := c.loadProject(ctx, a.OrgID, project)
	if err != nil {
		return apitypes.Placement{}, err
	}
	if err := notArchived(p); err != nil {
		return apitypes.Placement{}, err
	}
	srv, err := c.loadServer(ctx, server)
	if err != nil {
		return apitypes.Placement{}, err
	}
	if !acceptsKind(srv, kind) {
		return apitypes.Placement{}, invalid("server %s doesn't accept %s environments; allow them with `dock server update %s --%s`", srv.Name, kindWords(kind), srv.Name, kindWords(kind))
	}
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountKindEnvironments(ctx, store.CountKindEnvironmentsParams{ProjectID: p.ID, Kind: string(kind)})
		if err != nil {
			return err
		}
		if n > 0 {
			pl, err := q.GetPlacement(ctx, store.GetPlacementParams{ProjectID: p.ID, Kind: string(kind)})
			if err != nil {
				return err
			}
			if pl.ServerID == srv.ID {
				return nil
			}
			return conflict("project %s already has %s environments on another server; moving them isn't supported yet", p.Name, kindWords(kind))
		}
		return q.UpsertPlacement(ctx, store.UpsertPlacementParams{ProjectID: p.ID, Kind: string(kind), ServerID: srv.ID, Pinned: true})
	})
	if err != nil {
		return apitypes.Placement{}, err
	}
	c.audit(ctx, a, "project.pin", &p, nil, p.Name, fmt.Sprintf("pinned %s environments to server %s", kindWords(kind), srv.Name))
	return apitypes.Placement{Kind: kind, Server: srv.Name, Pinned: true}, nil
}

func (c *Core) loadServer(ctx context.Context, name string) (store.Server, error) {
	s, err := c.store.GetServerByName(ctx, name)
	if store.IsNotFound(err) {
		return s, notFound("server %q not found", name)
	}
	return s, err
}

func (c *Core) online(serverID int64) bool { return c.connected(serverID) != nil }

func (c *Core) connected(serverID int64) node.Runtime {
	if serverID == c.localID {
		return c.rt
	}
	if c.nodes != nil && !c.isRevoked(serverID) {
		if rt, ok := c.nodes.Runtime(serverID); ok {
			return rt
		}
	}
	return nil
}

func fanOut(ctx context.Context, n int, timeout time.Duration, fn func(ctx context.Context, i int)) {
	run := func(i int) {
		defer recovered(slog.Default(), "a call to one server of several")
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		fn(ctx, i)
	}
	if n == 1 {
		run(0)
		return
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { run(i) })
	}
	wg.Wait()
}

func (c *Core) runtimeFor(serverID int64) (node.Runtime, error) {
	if rt := c.connected(serverID); rt != nil {
		return rt, nil
	}
	s, err := c.store.GetServer(context.Background(), serverID)
	switch {
	case err == nil && s.RevokedAt != nil:
		return nil, errf(apitypes.CodeServerOffline, "the server is revoked; a platform operator has to join it again")
	case c.nodes != nil && c.nodes.State(serverID).Status == remote.StatusIncompatible:
		return nil, errf(apitypes.CodeServerOffline, "the server runs a dock this control plane can't drive; a platform operator has to update it")
	}
	return nil, errf(apitypes.CodeServerOffline, "the server is offline; try again once it is back")
}

func (c *Core) runtime(serverID int64) node.Runtime {
	rt, err := c.runtimeFor(serverID)
	if err != nil {
		return offlineRuntime{err}
	}
	return rt
}

type offlineRuntime struct{ err error }

var _ node.Runtime = offlineRuntime{}

func (o offlineRuntime) Pull(context.Context, string, io.Writer, ...node.PullOptions) (string, error) {
	return "", o.err
}
func (o offlineRuntime) HasImage(context.Context, string) (bool, error) { return false, o.err }
func (o offlineRuntime) RemoveImage(context.Context, string) error      { return o.err }
func (o offlineRuntime) PruneImages(context.Context, node.PruneImagesRequest) (node.PruneResult, error) {
	return node.PruneResult{}, o.err
}

func (o offlineRuntime) DiskUsage(context.Context, node.PruneImagesRequest) (node.DiskUsage, error) {
	return node.DiskUsage{}, o.err
}
func (o offlineRuntime) PruneBuildCache(context.Context, int64) (node.PruneResult, error) {
	return node.PruneResult{}, o.err
}
func (o offlineRuntime) WarmBuilder(context.Context) error { return o.err }
func (o offlineRuntime) ConfigureBuilder(context.Context, node.BuilderSettings) error {
	return o.err
}
func (o offlineRuntime) BuilderStatus(context.Context) (node.BuilderStatus, error) {
	return node.BuilderStatus{}, o.err
}
func (o offlineRuntime) EnsureNetwork(context.Context, string, node.Labels) error { return o.err }
func (o offlineRuntime) Resume(context.Context, string) error                     { return o.err }
func (o offlineRuntime) OpenRequests(context.Context, []string) (int, error)      { return 0, o.err }
func (o offlineRuntime) RemoveNetwork(context.Context, string, node.Labels) error { return o.err }
func (o offlineRuntime) EnsureVolume(context.Context, string, node.Labels) error  { return o.err }
func (o offlineRuntime) RemoveVolume(context.Context, string, node.Labels) error  { return o.err }
func (o offlineRuntime) Start(context.Context, node.ContainerSpec) (node.Container, error) {
	return node.Container{}, o.err
}
func (o offlineRuntime) Stop(context.Context, string, time.Duration) error        { return o.err }
func (o offlineRuntime) Restart(context.Context, string, time.Duration) error     { return o.err }
func (o offlineRuntime) Remove(context.Context, string, node.RemoveOptions) error { return o.err }
func (o offlineRuntime) Inspect(context.Context, string) (node.Container, error) {
	return node.Container{}, o.err
}
func (o offlineRuntime) List(context.Context) ([]node.Container, error) { return nil, o.err }
func (o offlineRuntime) AllContainers(context.Context) ([]node.HostContainer, error) {
	return nil, o.err
}
func (o offlineRuntime) ControlContainer(context.Context, node.ContainerControl) error { return o.err }
func (o offlineRuntime) ForeignLogs(context.Context, string, node.LogOptions) (<-chan node.LogLine, error) {
	return nil, o.err
}
func (o offlineRuntime) ReleaseContainers(context.Context, node.Labels) ([]string, error) {
	return nil, o.err
}
func (o offlineRuntime) HealthCheck(context.Context, node.Container, node.HealthCheck) error {
	return o.err
}
func (o offlineRuntime) Logs(context.Context, string, node.LogOptions) (<-chan node.LogLine, error) {
	return nil, o.err
}
func (o offlineRuntime) Events(context.Context) (<-chan node.ContainerEvent, error) {
	return nil, o.err
}
func (o offlineRuntime) Dial(context.Context, node.DialRequest) (net.Conn, error) { return nil, o.err }
func (o offlineRuntime) Exec(context.Context, node.ExecRequest) (int, error)      { return 0, o.err }
func (o offlineRuntime) HostShell(context.Context, node.HostShellRequest) (int, error) {
	return 0, o.err
}
func (o offlineRuntime) RunJob(context.Context, node.JobSpec) (node.JobResult, error) {
	return node.JobResult{}, o.err
}
func (o offlineRuntime) EnsureSidecar(context.Context, node.SidecarSpec) error { return o.err }
func (o offlineRuntime) RemoveSidecar(context.Context, string, node.Labels) error {
	return o.err
}
func (o offlineRuntime) Build(context.Context, node.BuildRequest) (node.Built, error) {
	return node.Built{}, o.err
}
func (o offlineRuntime) ApplyRoutes(context.Context, []node.Route, []node.Certificate) error {
	return o.err
}
func (o offlineRuntime) CheckDomain(context.Context, string, string) (node.DomainCheck, error) {
	return node.DomainCheck{}, o.err
}
func (o offlineRuntime) Forward(context.Context, int) (net.Listener, error) { return nil, o.err }
func (o offlineRuntime) HostStats(context.Context) (node.HostStats, error) {
	return node.HostStats{}, o.err
}
func (o offlineRuntime) ContainerStats(context.Context, []string) ([]node.ContainerStats, error) {
	return nil, o.err
}
func (o offlineRuntime) DrainTraffic(context.Context) ([]node.HostTraffic, error) { return nil, o.err }
func (o offlineRuntime) EnsureTunnel(context.Context, *node.TunnelSpec) error     { return o.err }
func (o offlineRuntime) SetAnalytics(context.Context, node.AnalyticsConfig) error { return o.err }
func (o offlineRuntime) TailSpool(context.Context, node.Spool, uint64) (<-chan node.SpoolBatch, error) {
	return nil, o.err
}
func (o offlineRuntime) AckSpool(context.Context, node.Spool, uint64, int) error { return o.err }
func (o offlineRuntime) EnsureAnalyticsStore(context.Context, node.AnalyticsStoreSpec) error {
	return o.err
}
func (o offlineRuntime) RemoveAnalyticsStore(context.Context, node.StoreKind) error { return o.err }
func (o offlineRuntime) StopAnalyticsStore(context.Context, node.StoreKind) error   { return o.err }
func (o offlineRuntime) DialAnalyticsStore(context.Context, node.StoreKind) (net.Conn, error) {
	return nil, o.err
}
func (o offlineRuntime) ArchiveLogs(context.Context, string, node.LogLimits) (node.LogArchive, error) {
	return node.LogArchive{}, o.err
}
func (o offlineRuntime) ArchivedLogs(context.Context, node.LogArchiveQuery) (<-chan node.LogLine, error) {
	return nil, o.err
}
func (o offlineRuntime) PruneLogs(context.Context, node.LogPrune) (node.PruneResult, error) {
	return node.PruneResult{}, o.err
}
func (o offlineRuntime) CheckHost(context.Context) ([]node.HostCheck, error) { return nil, o.err }
func (o offlineRuntime) Probe(context.Context, node.ProbeRequest) (node.ProbeResult, error) {
	return node.ProbeResult{}, o.err
}
func (o offlineRuntime) SBOM(context.Context, node.SBOMRequest, io.Writer) (node.SBOMResult, error) {
	return node.SBOMResult{}, o.err
}
func (o offlineRuntime) Match(context.Context, node.MatchRequest, io.Reader, func(node.Finding) error) (node.MatchResult, error) {
	return node.MatchResult{}, o.err
}
func (o offlineRuntime) ScanDatabase(context.Context, node.ScanDatabaseRequest) (node.ScanDatabase, error) {
	return node.ScanDatabase{}, o.err
}
func (o offlineRuntime) ImageDigest(context.Context, string) (string, error) { return "", o.err }
func (o offlineRuntime) RemoteDigest(context.Context, string, node.PullOptions) (string, error) {
	return "", o.err
}
func (o offlineRuntime) PruneScanDatabase(context.Context, node.ScanDatabasePrune) (node.PruneResult, error) {
	return node.PruneResult{}, o.err
}
func (o offlineRuntime) ImportScanDatabase(context.Context, node.ScanDatabaseRequest, io.Reader, int64) (node.ScanDatabase, error) {
	return node.ScanDatabase{}, o.err
}

// checkMoveMemory refuses a move of es to a server whose memory, less the
// limits of the services already placed there, doesn't fit needMB. It
// counts limits, not use, so MoveEnvironmentRequest.OverMemory skips it.
func (c *Core) checkMoveMemory(ctx context.Context, es envScope, to store.Server, needMB int64) error {
	loads, err := c.store.ListServerLoads(ctx, int64(c.cfg.Defaults.MemoryMB))
	if err != nil {
		return err
	}
	for _, l := range loads {
		if l.Server.ID != to.ID || l.Server.MemoryBytes == 0 {
			continue
		}
		if free := l.Server.MemoryBytes>>20 - l.ReservedMb; needMB > free {
			return conflict("server %s has %d MB of memory free and %s's services reserve %d MB; free memory there, pick another server, or move it anyway with `dock env move %s -p %s --to %s --over-memory`",
				to.Name, max(free, 0), es, needMB, es.env.Name, es.project.Name, to.Name)
		}
	}
	return nil
}
