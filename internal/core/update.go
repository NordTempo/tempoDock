package core

import (
	"context"
	"fmt"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/updates"
	"github.com/NordTempo/tempoDock/internal/store"
)

// updateDrainWait is updates.Deps.DrainWait, zero for its default;
// tests shorten it.
var updateDrainWait time.Duration

type updatesHost struct{ c *Core }

var _ updates.Host = updatesHost{}

func (h updatesHost) Nodes() updates.Nodes {
	if h.c.nodes == nil {
		return nil
	}
	return h.c.nodes
}

func (h updatesHost) ServerStatus(s store.Server) apitypes.ServerStatus { return h.c.serverStatus(s) }

func (h updatesHost) ServerLinkChanged(ctx context.Context, serverID int64) {
	h.c.serverLinkChanged(ctx, serverID)
}

func (h updatesHost) Audit(ctx context.Context, action, target, summary string) {
	h.c.audit(ctx, System, action, nil, nil, target, summary)
}

func (h updatesHost) Publish(st apitypes.UpdateStatus) {
	h.c.bus.publish(busEvent{serverStats: true, ev: apitypes.Event{Type: apitypes.EventUpdate, Update: &st}})
}

// UpdateStatus describes updating Dock (updates.Service.Status).
// Operators only.
func (c *Core) UpdateStatus(ctx context.Context, a Actor, refresh bool) (apitypes.UpdateStatus, error) {
	if err := a.requirePlatform(PlatformView, "checking for updates"); err != nil {
		return apitypes.UpdateStatus{}, err
	}
	return c.updates.Status(ctx, refresh)
}

// SetUpdateChannel switches which releases updates offer
// (updates.Service.SetChannel). Answers as UpdateStatus does. Needs
// updates.apply.
func (c *Core) SetUpdateChannel(ctx context.Context, a Actor, req apitypes.SetUpdateChannelRequest) (apitypes.UpdateStatus, error) {
	if err := a.requirePlatform(UpdatesApply, "switching the update channel"); err != nil {
		return apitypes.UpdateStatus{}, err
	}
	was, err := c.updates.SetChannel(ctx, a.String(), req.Channel)
	if err != nil {
		return apitypes.UpdateStatus{}, err
	}
	if was != req.Channel {
		c.audit(ctx, a.platform(), "platform.update_channel", nil, nil, "dock", fmt.Sprintf("switched updates from the %s channel to %s", was, req.Channel))
	}
	return c.UpdateStatus(ctx, a, false)
}

// StartUpdate updates Dock to req.Version, the newest release when empty
// (updates.Service.Start). Operators only.
func (c *Core) StartUpdate(ctx context.Context, a Actor, req apitypes.StartUpdateRequest) (apitypes.UpdateStatus, error) {
	if err := a.requirePlatform(UpdatesApply, "updating Dock"); err != nil {
		return apitypes.UpdateStatus{}, err
	}
	return c.updates.Start(ctx, a.Name, req.Version, func(summary string) {
		c.audit(ctx, a.platform(), "platform.update_started", nil, nil, "dock", summary)
	})
}

// UpdateHold refuses changes while the updater replaces this control
// plane (updates.Service.Hold).
func (c *Core) UpdateHold() error { return c.updates.Hold() }

// BeginChange admits a change unless an update holds them; done marks it
// finished (updates.Service.BeginChange).
func (c *Core) BeginChange() (done func(), err error) { return c.updates.BeginChange() }

// UpdateFinished takes the updater's result (updates.Service.Finished).
func (c *Core) UpdateFinished(ctx context.Context) { c.updates.Finished(ctx) }
