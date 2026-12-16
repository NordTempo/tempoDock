package core

import (
	"context"
	"strconv"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Connection alerts (ADR 0062): the platform's connections to Cloudflare,
// the GitHub App, backup storage and the platform registry raise a
// platform alert when a call Dock makes anyway fails, and resolve it when
// one succeeds. Nothing checks them on a timer: a connection nobody uses
// can't be seen failing, and isn't hurting anyone either. An org's own
// Cloudflare connection or GitHub App raises its org's alert instead.
//
// Keys: cloudflare:<connection ID>, github:app:<App ID>, storage:<repository URL>,
// registry:prune, registry:push and registry:bucket (RegistryBucketChanged),
// and alert_channel:<channel ID> for a broken alert channel (channels.Service.Failed).
// firewall:<server ID> is the same kind of alert, for a server without its
// app firewall (firewall_alert.go).

func (c *Core) connectionFailed(ctx context.Context, key, conn, title, msg, command string) {
	c.connectionFailedIn(ctx, 0, key, conn, title, msg, command)
}

func (c *Core) connectionFailedIn(ctx context.Context, org int64, key, conn, title, msg, command string) {
	if ctx.Err() != nil {
		return
	}
	c.alerting.Signal(ctx, alerts.Signal{
		Key: key, Kind: apitypes.AlertConnection, Severity: apitypes.SeverityWarning,
		Title: title, Message: msg, Command: command, Target: &apitypes.AlertTarget{Connection: conn}, OrgID: org,
	})
}

func (c *Core) cloudflareFailed(ctx context.Context, conn store.CloudflareConnection, msg, command string) {
	c.connectionFailedIn(ctx, cfOwner(conn), cloudflareAlertKey(conn.ID), "cloudflare:"+conn.Name,
		"Cloudflare connection "+conn.Name+" is failing", msg, command)
}

func (c *Core) connectionWorks(ctx context.Context, key string) {
	c.alerting.Signal(ctx, alerts.Signal{Key: key, Resolve: true})
}

func cloudflareAlertKey(id int64) string { return "cloudflare:" + strconv.FormatInt(id, 10) }

func githubAppAlertKey(id int64) string { return "github:app:" + strconv.FormatInt(id, 10) }
