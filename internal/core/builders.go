package core

import (
	"context"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/builders"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Builders set from Dock (ADR 0113): the console's Builders page and
// `dock builder`, over internal/core/builders. Servers' names are the
// platform's (ADR 0027), so every operation here is a platform one.

// ListBuilders lists the builders with BuildKit's state on each, asked of
// them side by side. Platform viewers and operators.
func (c *Core) ListBuilders(ctx context.Context, a Actor) (apitypes.Builders, error) {
	if err := a.requirePlatform(PlatformView, "listing servers"); err != nil {
		return apitypes.Builders{}, err
	}
	return c.builders.List(ctx)
}

// AddBuilder makes a server a builder: Dock turns building on there, with
// req's settings, and memory sized from the server when unset (and not
// kept from when it built before). Operators.
func (c *Core) AddBuilder(ctx context.Context, a Actor, req apitypes.AddBuilderRequest) (apitypes.Builder, error) {
	srv, err := c.managedServer(ctx, a, req.Server)
	if err != nil {
		return apitypes.Builder{}, err
	}
	return c.builders.Add(ctx, srv, req.UpdateBuilderRequest, c.auditServer(ctx, a, srv))
}

// UpdateBuilder changes a builder's settings. Operators.
func (c *Core) UpdateBuilder(ctx context.Context, a Actor, name string, req apitypes.UpdateBuilderRequest) (apitypes.Builder, error) {
	srv, err := c.managedServer(ctx, a, name)
	if err != nil {
		return apitypes.Builder{}, err
	}
	return c.builders.Update(ctx, srv, req, c.auditServer(ctx, a, srv))
}

// RemoveBuilder stops a server building: builds running there finish,
// new ones go to other builders. Its settings stay for if it builds
// again. Operators.
func (c *Core) RemoveBuilder(ctx context.Context, a Actor, name string) error {
	srv, err := c.managedServer(ctx, a, name)
	if err != nil {
		return err
	}
	return c.builders.Remove(ctx, srv, c.auditServer(ctx, a, srv))
}

func (c *Core) managedServer(ctx context.Context, a Actor, name string) (store.Server, error) {
	if err := a.requirePlatform(ServersManage, "managing servers"); err != nil {
		return store.Server{}, err
	}
	return c.loadServer(ctx, name)
}

func (c *Core) auditServer(ctx context.Context, a Actor, srv store.Server) builders.Audit {
	return func(action, summary string) {
		c.audit(ctx, a.platform(), action, nil, nil, "server "+srv.Name, summary)
	}
}

// buildersHost is core as builders.Host.
type buildersHost struct{ c *Core }

var _ builders.Host = buildersHost{}

func (h buildersHost) Remote() bool                                { return h.c.nodes != nil }
func (h buildersHost) State(serverID int64) remote.State           { return h.c.nodes.State(serverID) }
func (h buildersHost) Status(s store.Server) apitypes.ServerStatus { return h.c.serverStatus(s) }
func (h buildersHost) Connected(serverID int64) node.Runtime       { return h.c.connected(serverID) }
func (h buildersHost) Runtime(serverID int64) (node.Runtime, error) {
	return h.c.runtimeFor(serverID)
}
func (h buildersHost) NodeErr(serverID int64, err error) error { return h.c.nodeErr(serverID, err) }
func (h buildersHost) FanOut(ctx context.Context, n int, timeout time.Duration, fn func(ctx context.Context, i int)) {
	fanOut(ctx, n, timeout, fn)
}
func (h buildersHost) Publish(ctx context.Context, serverID int64) { h.c.publishServer(ctx, serverID) }
func (h buildersHost) ScansChanged()                               { h.c.scans.Kick() }
func (h buildersHost) QueueChanged(orgs []int64)                   { h.c.queueChanged(orgs) }
