package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

func toStatusHook(h store.StatusHook) apitypes.StatusHook {
	out := apitypes.StatusHook{Name: h.Name, Kind: apitypes.StatusHookKind(h.Kind), Target: h.Target, LastSentAt: h.LastSentAt,
		CreatedAt: h.CreatedAt, CreatedBy: h.CreatedBy}
	if h.LastErrorAt != nil && (h.LastSentAt == nil || h.LastErrorAt.After(*h.LastSentAt)) {
		out.LastError, out.LastErrorAt = h.LastError, h.LastErrorAt
	}
	return out
}

// ListStatusHooks lists a page's hooks, without their URLs' paths or
// secrets. Organization admins.
func (c *Core) ListStatusHooks(ctx context.Context, a Actor, slug string) ([]apitypes.StatusHook, error) {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeAdmin, "reading a status page's hooks")
	if err != nil {
		return nil, err
	}
	rows, err := c.store.ListStatusHooks(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.StatusHook, len(rows))
	for i, r := range rows {
		out[i] = toStatusHook(r)
	}
	return out, nil
}

// AddStatusHook adds a hook to a page. A webhook without a secret gets a
// generated one, returned only here. Organization admins.
func (c *Core) AddStatusHook(ctx context.Context, a Actor, slug string, req apitypes.AddStatusHookRequest) (apitypes.CreatedStatusHook, error) {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeAdmin, "adding a status page hook")
	if err != nil {
		return apitypes.CreatedStatusHook{}, err
	}
	if err := validName("hook", req.Name); err != nil {
		return apitypes.CreatedStatusHook{}, err
	}
	u, perr := url.Parse(req.URL)
	if perr != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return apitypes.CreatedStatusHook{}, invalid("a hook needs an https:// URL: the %s incoming webhook's address", req.Kind)
	}

	if err := c.alerts.orgGuard.HostErr(u.Hostname()); err != nil {
		return apitypes.CreatedStatusHook{}, invalid("%v", err)
	}
	secret, generated := req.Secret, ""
	switch req.Kind {
	case apitypes.HookWebhook:
		if secret == "" {
			b := make([]byte, 32)
			_, _ = rand.Read(b)
			secret = hex.EncodeToString(b)
			generated = secret
		}
	case apitypes.HookSlack, apitypes.HookDiscord:
		if req.Secret != "" {
			return apitypes.CreatedStatusHook{}, invalid("only webhook hooks are signed; %s hooks take no secret", req.Kind)
		}
	default:
		return apitypes.CreatedStatusHook{}, invalid("a hook's kind is slack, discord or webhook")
	}
	sealed, err := c.statusHooks.Seal(p.ID, req.Name, req.URL, secret)
	if err != nil {
		return apitypes.CreatedStatusHook{}, err
	}
	target := u.Scheme + "://" + u.Host
	var row store.StatusHook
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		hooks, err := q.ListStatusHooks(ctx, p.ID)
		if err != nil {
			return err
		}
		if len(hooks) >= statusMaxHooks {
			return conflict("status page %s has %d hooks, the most it may have; remove one first (`dock status-page hook remove`)", p.Slug, len(hooks))
		}
		row, err = q.CreateStatusHook(ctx, store.CreateStatusHookParams{PageID: p.ID, Name: req.Name, Kind: string(req.Kind),
			Target: target, Config: sealed, CreatedAt: now(), CreatedBy: a.Name})
		return err
	})
	if store.IsUnique(err) {
		return apitypes.CreatedStatusHook{}, conflict("status page %s has a hook called %s; remove it first to change it", p.Slug, req.Name)
	}
	if err != nil {
		return apitypes.CreatedStatusHook{}, err
	}
	c.audit(ctx, a, "status_page.hook_add", nil, nil, "status page "+p.Slug, fmt.Sprintf("status page %s: added %s hook %s to %s", p.Slug, req.Kind, req.Name, target))
	return apitypes.CreatedStatusHook{Hook: toStatusHook(row), Secret: generated}, nil
}

func (c *Core) statusHook(ctx context.Context, p store.StatusPage, name string) (store.StatusHook, error) {
	h, err := c.store.GetStatusHook(ctx, store.GetStatusHookParams{PageID: p.ID, Name: name})
	if store.IsNotFound(err) {
		return h, notFound("status page %s has no hook %q; `dock status-page hook list %s` lists them", p.Slug, name, p.Slug)
	}
	return h, err
}

// RemoveStatusHook removes a page's hook; posts it is retrying stop with
// the next attempt. Organization admins.
func (c *Core) RemoveStatusHook(ctx context.Context, a Actor, slug, name string) error {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeAdmin, "removing a status page hook")
	if err != nil {
		return err
	}
	h, err := c.statusHook(ctx, p, name)
	if err != nil {
		return err
	}
	if err := c.store.DeleteStatusHook(ctx, h.ID); err != nil {
		return err
	}
	c.audit(ctx, a, "status_page.hook_remove", nil, nil, "status page "+p.Slug, "status page "+p.Slug+": removed hook "+name)
	return nil
}

// TestStatusHook posts a test update to a page's hook once, without
// retries, and says how it went; the outcome is recorded on the hook.
// Organization admins.
func (c *Core) TestStatusHook(ctx context.Context, a Actor, slug, name string) (apitypes.StatusHookTest, error) {
	p, err := c.loadStatusPage(ctx, a, slug, apitypes.ScopeAdmin, "testing a status page hook")
	if err != nil {
		return apitypes.StatusHookTest{}, err
	}
	h, err := c.statusHook(ctx, p, name)
	if err != nil {
		return apitypes.StatusHookTest{}, err
	}
	t := now()
	post := apitypes.StatusHookPost{Event: "test", SentAt: t, Page: apitypes.StatusHookPage{Title: p.Title, URL: c.statusPageURL(ctx, p)},
		Incident: apitypes.StatusHookIncident{ID: "test", Kind: apitypes.KindIncident, Title: "Test from Dock", State: apitypes.IncidentResolved,
			Components: []apitypes.StatusImpact{}, StartsAt: t},
		Update: apitypes.StatusHookUpdateBody{State: apitypes.IncidentResolved, Message: "Hook " + name + " works: updates of " + p.Title + " come here.", At: t}}
	out := apitypes.StatusHookTest{OK: true}
	if err := c.statusHooks.Test(ctx, h, post); err != nil {
		out.OK, out.Error = false, err.Error()
	}
	if h, err = c.store.GetStatusHookByID(ctx, h.ID); err != nil {
		return out, err
	}
	out.Hook = toStatusHook(h)
	return out, nil
}
