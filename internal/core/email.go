package core

import (
	"cmp"
	"context"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/email"
	"github.com/NordTempo/tempoDock/internal/store"
)

type emailHost struct{ c *Core }

var _ email.Host = emailHost{}

func (h emailHost) PublicURL() string { return h.c.publicURL() }

func (h emailHost) SiteName() string { return h.c.siteName() }

func (h emailHost) Publish(orgID *int64, ev apitypes.Event) {
	if orgID != nil {
		h.c.bus.publish(busEvent{orgID: *orgID, adminsOnly: true, ev: ev})
	}
	h.c.bus.publish(busEvent{serverStats: true, ev: ev})
}

func (c *Core) siteName() string {
	return cmp.Or(c.publicHost(), "this server")
}

// EmailSettings is the platform's SMTP server and how sending goes.
// Operators only.
func (c *Core) EmailSettings(ctx context.Context, a Actor) (apitypes.EmailSettings, error) {
	if err := a.requirePlatform(PlatformView, "reading the email settings"); err != nil {
		return apitypes.EmailSettings{}, err
	}
	return c.email.Settings(ctx)
}

// SetEmail sets the platform's SMTP server. Operators only, recently
// confirmed (ADR 0057): it decides where every invite link goes. Mail
// waiting for a retry is tried again at once, as the fix may be this.
func (c *Core) SetEmail(ctx context.Context, a Actor, req apitypes.SetEmailRequest) (apitypes.EmailSettings, error) {
	if err := a.requirePlatform(PlatformSettings, "setting up email"); err != nil {
		return apitypes.EmailSettings{}, err
	}
	if err := a.requireRecent("setting up email"); err != nil {
		return apitypes.EmailSettings{}, err
	}
	summary, err := c.email.Set(ctx, a.Name, req)
	if err != nil {
		return apitypes.EmailSettings{}, err
	}
	c.audit(ctx, a.platform(), "platform.email_set", nil, nil, "email", summary)
	return c.email.Settings(ctx)
}

// RemoveEmail turns Dock's email off: the settings go, and mail still
// queued is given up on. Operators only, recently confirmed.
func (c *Core) RemoveEmail(ctx context.Context, a Actor) (apitypes.EmailSettings, error) {
	if err := a.requirePlatform(PlatformSettings, "turning email off"); err != nil {
		return apitypes.EmailSettings{}, err
	}
	if err := a.requireRecent("turning email off"); err != nil {
		return apitypes.EmailSettings{}, err
	}
	removed, err := c.email.Remove(ctx)
	if err != nil {
		return apitypes.EmailSettings{}, err
	}
	if removed {
		c.audit(ctx, a.platform(), "platform.email_clear", nil, nil, "email", "turned Dock's email off")
	}
	return c.email.Settings(ctx)
}

// TestEmail sends a test mail now, to req.To or the operator's own
// address, and says how it went; the outcome is the server's status too.
// It skips the outbox's queue and its limits, but is listed with the
// rest. Operators only.
func (c *Core) TestEmail(ctx context.Context, a Actor, req apitypes.TestEmailRequest) (apitypes.EmailTest, error) {
	if err := a.requirePlatform(PlatformSettings, "sending a test email"); err != nil {
		return apitypes.EmailTest{}, err
	}
	out, summary, err := c.email.Test(ctx, cmp.Or(a.DisplayName, a.Name), cmp.Or(strings.TrimSpace(req.To), a.Email))
	if summary != "" {
		c.audit(ctx, a.platform(), "platform.email_test", nil, nil, out.To, summary)
	}
	return out, err
}

// EmailLog is the latest mails, newest first. Operators only.
func (c *Core) EmailLog(ctx context.Context, a Actor, limit int) (apitypes.EmailLog, error) {
	if err := a.requirePlatform(PlatformView, "reading the mail Dock sent"); err != nil {
		return apitypes.EmailLog{}, err
	}
	return c.email.Log(ctx, limit)
}

func (c *Core) noticeFor(ctx context.Context, a Actor, u store.User, what string) {
	var by string
	if a.UserID != u.ID {
		by = cmp.Or(a.DisplayName, a.Name)
	}
	c.email.Notice(ctx, u, what, by)
}

// MyEmail is which optional mail the calling user gets. Users only.
func (c *Core) MyEmail(ctx context.Context, a Actor) (apitypes.MyEmail, error) {
	if a.UserID == 0 {
		return apitypes.MyEmail{}, invalid("only users get email; API tokens have no account")
	}
	u, err := c.store.GetUser(ctx, a.UserID)
	if err != nil {
		return apitypes.MyEmail{}, err
	}
	return apitypes.MyEmail{AccessRequests: u.EmailRequests}, nil
}

// SetMyEmail turns the calling user's optional mail on or off. Users
// only, from a session or a `dock login` token.
func (c *Core) SetMyEmail(ctx context.Context, a Actor, req apitypes.MyEmail) (apitypes.MyEmail, error) {
	if a.UserID == 0 {
		return apitypes.MyEmail{}, invalid("only users get email; API tokens have no account")
	}
	if err := c.store.SetUserEmailRequests(ctx, store.SetUserEmailRequestsParams{EmailRequests: req.AccessRequests, ID: a.UserID}); err != nil {
		return apitypes.MyEmail{}, err
	}
	state := "off"
	if req.AccessRequests {
		state = "on"
	}
	c.audit(ctx, a.platform(), "user.email_requests", nil, nil, a.Email, "turned access request emails "+state)
	return req, nil
}
