package core

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts/channels"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Alert channels (ADR 0020, internal/core/alerts/channels): core
// authorizes and audits adding, removing and testing them, and builds the
// clients that reach them.

// deliveryBackoff is the wait before each attempt to deliver to an alert
// channel or a status page's hook; groupWindow how long a channel's
// sender waits to send alerts raised together as one. Variables for
// tests, which set them before New: the channels copy them there.
var (
	deliveryBackoff = []time.Duration{0, 10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute}
	groupWindow     = 10 * time.Second
)

const (
	deliveryTimeout = 15 * time.Second

	defaultRenotify = 240
)

func newChannelClient(g *egress.Guard) *http.Client {
	return &http.Client{
		Timeout:       deliveryTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: deliveryTimeout, Control: g.Control}).DialContext,
			TLSHandshakeTimeout: deliveryTimeout,
			DisableKeepAlives:   true,
		},
	}
}

// AllowLoopbackAlertChannels lets alert channels deliver to this server's
// own addresses, which they never may in production (egress.Guard.AddrErr).
// For tests whose receivers listen on 127.0.0.1.
func (c *Core) AllowLoopbackAlertChannels(allow bool) {
	c.alerts.guard.AllowLoopback(allow)
	c.alerts.orgGuard.AllowLoopback(allow)
}

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

func toChannel(ch store.AlertChannel) apitypes.AlertChannel {
	out := apitypes.AlertChannel{
		Name: ch.Name, Kind: apitypes.AlertChannelKind(ch.Kind), Target: ch.Target,
		MinSeverity: apitypes.AlertSeverity(ch.MinSeverity), RenotifyMinutes: int(ch.RenotifyMinutes), Errors: ch.Errors,
		CreatedAt: ch.CreatedAt, LastSentAt: ch.LastSentAt, LastErrorAt: ch.LastErrorAt, Failures: int(ch.Failures),
	}
	if ch.LastErrorAt != nil {
		out.LastError = ch.LastError
	}
	return out
}

func channelsIn(a Actor, platform bool, action string) (int64, error) {
	if platform {
		return 0, a.requirePlatform(PlatformAlerts, action)
	}
	return a.OrgID, a.requireUnlimited(apitypes.ScopeAdmin, action)
}

func channelAudit(a Actor, org int64) Actor {
	if org == 0 {
		return a.platform()
	}
	return a
}

// ListAlertChannels lists the org's channels (with platform, the
// platform's), without their secrets.
func (c *Core) ListAlertChannels(ctx context.Context, a Actor, platform bool) ([]apitypes.AlertChannel, error) {
	org, err := channelsIn(a, platform, "reading alert channels")
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListAlertChannels(ctx, org)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.AlertChannel, len(rows))
	for i, r := range rows {
		out[i] = toChannel(r)
	}
	return out, nil
}

// CreateAlertChannel adds a channel to the org (with platform, to the
// platform). A webhook without a secret gets a generated one, returned
// only here.
func (c *Core) CreateAlertChannel(ctx context.Context, a Actor, platform bool, req apitypes.CreateAlertChannelRequest) (apitypes.CreatedAlertChannel, error) {
	org, err := channelsIn(a, platform, "adding alert channels")
	if err != nil {
		return apitypes.CreatedAlertChannel{}, err
	}
	if err := validName("channel", req.Name); err != nil {
		return apitypes.CreatedAlertChannel{}, err
	}
	cfg, target, generated, err := c.channels.Settings(req, !platform)
	if err != nil {
		return apitypes.CreatedAlertChannel{}, err
	}
	sev := req.MinSeverity
	if sev == "" {
		sev = apitypes.SeverityWarning
	}
	if sev != apitypes.SeverityWarning && sev != apitypes.SeverityCritical {
		return apitypes.CreatedAlertChannel{}, invalid("min severity must be warning or critical")
	}
	renotify := defaultRenotify
	if req.RenotifyMinutes != nil {
		renotify = *req.RenotifyMinutes
	}
	if renotify < 0 || renotify > 7*24*60 {
		return apitypes.CreatedAlertChannel{}, invalid("renotify minutes must be 0 (never) to 10080 (a week)")
	}
	orgID := orgRef(org)
	sealed, err := c.channels.Seal(orgID, req.Name, cfg)
	if err != nil {
		return apitypes.CreatedAlertChannel{}, err
	}
	row, err := c.store.CreateAlertChannel(ctx, store.CreateAlertChannelParams{
		OrgID: orgID, Name: req.Name, Kind: string(req.Kind), Target: target, Config: sealed, MinSeverity: string(sev),
		RenotifyMinutes: int64(renotify), Errors: req.Errors, CreatedAt: now(),
	})
	if store.IsUnique(err) {
		return apitypes.CreatedAlertChannel{}, conflict("alert channel %q exists; remove it first to change it", req.Name)
	}
	if err != nil {
		return apitypes.CreatedAlertChannel{}, err
	}
	c.audit(ctx, channelAudit(a, org), "alert.channel_add", nil, nil, "alert channel "+req.Name,
		fmt.Sprintf("added %s alert channel %s to %s (%s and up%s)", req.Kind, req.Name, target, sev, errorsText(req.Errors)))
	out := apitypes.CreatedAlertChannel{Channel: toChannel(row), Secret: generated}
	if req.Kind == apitypes.ChannelEmail {
		if _, err := c.store.GetEmailSettings(ctx); store.IsNotFound(err) {
			out.Warning = emailNotSetUpWarning
		}
	}
	return out, nil
}

func errorsText(on bool) string {
	if on {
		return ", and error alerts"
	}
	return ", no error alerts"
}

// SetAlertChannel changes one of the org's channels (with platform, the
// platform's): whether it sends error alerts.
func (c *Core) SetAlertChannel(ctx context.Context, a Actor, platform bool, name string, req apitypes.SetAlertChannelRequest) (apitypes.AlertChannel, error) {
	org, err := channelsIn(a, platform, "changing alert channels")
	if err != nil {
		return apitypes.AlertChannel{}, err
	}
	ch, err := c.channel(ctx, org, name)
	if err != nil || req.Errors == nil || *req.Errors == ch.Errors {
		return toChannel(ch), err
	}
	if ch, err = c.store.SetAlertChannelErrors(ctx, store.SetAlertChannelErrorsParams{Errors: *req.Errors, ID: ch.ID}); err != nil {
		return apitypes.AlertChannel{}, err
	}
	sends := " now sends error alerts"
	if !ch.Errors {
		sends = " no longer sends error alerts"
	}
	c.audit(ctx, channelAudit(a, org), "alert.channel_set", nil, nil, "alert channel "+name, "alert channel "+name+sends)
	return toChannel(ch), nil
}

const emailNotSetUpWarning = "Email isn't set up on this Dock, so nothing reaches this channel yet. An operator sets it up with `dock email set` or the console's Email page; the channel then works as it is."

// RemoveAlertChannel deletes one of the org's channels (with platform, the
// platform's); notifications it is retrying stop with the next attempt.
func (c *Core) RemoveAlertChannel(ctx context.Context, a Actor, platform bool, name string) error {
	org, err := channelsIn(a, platform, "removing alert channels")
	if err != nil {
		return err
	}
	ch, err := c.channel(ctx, org, name)
	if err != nil {
		return err
	}
	if err := c.store.DeleteAlertChannel(ctx, ch.ID); err != nil {
		return err
	}
	c.connectionWorks(ctx, channels.AlertKey(ch.ID))
	c.audit(ctx, channelAudit(a, org), "alert.channel_remove", nil, nil, "alert channel "+name, "removed alert channel "+name)
	return nil
}

const emailTestEvery = time.Minute

// TestAlertChannel sends a test notification to one of the org's channels
// (with platform, the platform's) once, without retries, and reports how
// it went; the outcome is recorded on the channel like any delivery.
func (c *Core) TestAlertChannel(ctx context.Context, a Actor, platform bool, name string) (apitypes.AlertChannelTest, error) {
	org, err := channelsIn(a, platform, "testing alert channels")
	if err != nil {
		return apitypes.AlertChannelTest{}, err
	}
	ch, err := c.channel(ctx, org, name)
	if err != nil {
		return apitypes.AlertChannelTest{}, err
	}
	t := now()
	if apitypes.AlertChannelKind(ch.Kind) == apitypes.ChannelEmail {

		c.alerts.mu.Lock()
		if c.alerts.mailTested == nil {
			c.alerts.mailTested = map[int64]time.Time{}
		}
		last, tested := c.alerts.mailTested[org]
		wait := emailTestEvery - t.Sub(last)
		if !tested || wait <= 0 {
			c.alerts.mailTested[org] = t
		}
		c.alerts.mu.Unlock()
		if tested && wait > 0 {
			return apitypes.AlertChannelTest{}, errf(apitypes.CodeRateLimited, "an email channel was tested less than a minute ago; try again in %d seconds", int(wait.Seconds())+1)
		}
	}
	c.audit(ctx, channelAudit(a, org), "alert.channel_test", nil, nil, "alert channel "+name, "sent a test alert to channel "+name)
	n := apitypes.AlertNotification{Event: "test", SentAt: t, Alert: apitypes.Alert{
		Kind: "test", Severity: apitypes.SeverityWarning, Title: "Test alert from dock",
		Message: "Channel " + name + " works. Alerts at " + ch.MinSeverity + " and up come here.", OpenedAt: t, UpdatedAt: t,
	}}
	out := apitypes.AlertChannelTest{OK: true}
	if err := c.channels.Send(ctx, ch, n); err != nil {
		out.OK, out.Error = false, err.Error()
		c.channels.Failed(ctx, ch.ID, err)
	} else {
		c.channels.Sent(ctx, ch.ID)
	}
	if ch, err = c.store.GetAlertChannelByID(ctx, ch.ID); err != nil {
		return out, err
	}
	out.Channel = toChannel(ch)
	return out, nil
}

func (c *Core) channel(ctx context.Context, org int64, name string) (store.AlertChannel, error) {
	ch, err := c.store.GetAlertChannel(ctx, store.GetAlertChannelParams{Org: org, Name: name})
	if store.IsNotFound(err) {
		list := "`dock alerts channel list`"
		if org == 0 {
			list = "`dock alerts channel list --platform`"
		}
		return ch, notFound("alert channel %q not found; %s lists them", name, list)
	}
	return ch, err
}

func orgRef(org int64) *int64 {
	if org == 0 {
		return nil
	}
	return &org
}

// copyPlatformChannels makes the copies of platform channels that
// migration 0070 asked for: each into an org with an operator among its
// admins, so those orgs keep hearing about their services now that
// platform channels receive only platform alerts (ADR 0062). Each copy is
// sealed for its own row, written with its request's removal, and audited
// in the org's log. Start runs it; with nothing asked for it is one
// query.
func (c *Core) copyPlatformChannels(ctx context.Context) error {
	rows, err := c.store.ListAlertChannelCopies(ctx)
	if err != nil {
		return fmt.Errorf("list alert channel copies: %w", err)
	}
	for _, r := range rows {
		ch, org := r.AlertChannel, r.CopyOrgID
		cfg, err := c.channels.Open(ch)
		if err != nil {
			c.log.Error("alerts: copy a platform channel into an org", "channel", ch.Name, "org", org, "err", err)
			continue
		}
		sealed, err := c.channels.Seal(&org, ch.Name, cfg)
		if err != nil {
			return err
		}
		err = c.store.Tx(ctx, func(q *store.Queries) error {
			_, err := q.CreateAlertChannel(ctx, store.CreateAlertChannelParams{
				OrgID: &org, Name: ch.Name, Kind: ch.Kind, Target: ch.Target, Config: sealed, MinSeverity: ch.MinSeverity,
				RenotifyMinutes: ch.RenotifyMinutes, Errors: ch.Errors, CreatedAt: now(),
			})
			if err != nil && !store.IsUnique(err) {
				return err
			}
			return q.DeleteAlertChannelCopy(ctx, store.DeleteAlertChannelCopyParams{ChannelID: ch.ID, OrgID: org})
		})
		if err != nil {
			return fmt.Errorf("copy alert channel %s: %w", ch.Name, err)
		}
		c.audit(ctx, System.InOrg(org), "alert.channel_add", nil, nil, "alert channel "+ch.Name,
			fmt.Sprintf("copied platform alert channel %s (%s to %s) into the organization: platform channels now get only platform alerts", ch.Name, ch.Kind, ch.Target))
	}
	return nil
}

// moveEmailChannels moves email channels that carry an SMTP server of
// their own (added before ADR 0079) onto Dock's email server, on start.
// A platform channel's server becomes the platform's when the platform
// has none yet: the operator set it up for this. Every channel keeps only
// its recipients. Each move is audited in its owner's log; a channel that
// doesn't open is logged and left as it is.
func (c *Core) moveEmailChannels(ctx context.Context) error {
	rows, err := c.store.ListEmailChannels(ctx)
	if err != nil {
		return err
	}
	for _, ch := range rows {
		cfg, err := c.channels.Open(ch)
		if err != nil {
			c.log.Warn("email channels: open a channel", "channel", ch.Name, "err", err)
			continue
		}
		if cfg.SMTP == nil {
			continue
		}
		old := *cfg.SMTP
		adopted := false
		if ch.OrgID == nil {
			if _, err := c.store.GetEmailSettings(ctx); store.IsNotFound(err) {
				if err := c.email.AdoptServer(ctx, old); err != nil {
					c.log.Warn("email channels: use a channel's server for Dock's email", "channel", ch.Name, "err", err)
				} else {
					adopted = true
					c.audit(ctx, System, "platform.email_set", nil, nil, "email",
						fmt.Sprintf("set Dock's email to send through %s, from alert channel %s", old.Host, ch.Name))
				}
			}
		}
		sealed, err := c.channels.Seal(ch.OrgID, ch.Name, channels.Config{To: old.To})
		if err != nil {
			return err
		}
		if err := c.store.SetAlertChannelConfig(ctx, store.SetAlertChannelConfigParams{Config: sealed, Target: strings.Join(old.To, ", "), ID: ch.ID}); err != nil {
			return err
		}
		a := System
		if ch.OrgID != nil {
			a = System.InOrg(*ch.OrgID)
		}
		summary := fmt.Sprintf("alert channel %s now sends through Dock's email server; its own SMTP server (%s) was removed", ch.Name, old.Host)
		if adopted {
			summary = fmt.Sprintf("alert channel %s's SMTP server (%s) is now Dock's email server, which the channel sends through", ch.Name, old.Host)
		}
		c.audit(ctx, a, "alert.channel_email", nil, nil, "alert channel "+ch.Name, summary)
	}
	return nil
}
