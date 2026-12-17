// Package hooks posts status page updates to the hooks a page's admins
// set (ADR 0073, phase 5): Slack and Discord incoming webhooks and signed
// JSON webhooks, where Dock posts every public update of the page's
// incidents and maintenance windows. They go out like alert channels: an
// org client that refuses private addresses (no redirects), a queue per
// hook and retries. There is no public subscribe form and no mail:
// letting anyone register URLs would have Dock post wherever a stranger
// says. Visitors follow the Atom feed instead.
//
// Core authorizes and audits the hooks' settings; a Service only seals
// and delivers.
package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts/channels"
	"github.com/NordTempo/tempoDock/internal/core/status"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Deps is what a Service needs from the rest of Dock.
type Deps struct {
	Store *store.Store
	Log   *slog.Logger
	// Pages reads the incidents an update belongs to; PageURL is a
	// page's address, "" while it has none.
	Pages   *status.Service
	PageURL func(ctx context.Context, p store.StatusPage) string
	// Box and Sealed seal a hook's settings (ADR 0041).
	Box    *secrets.Box
	Sealed secrets.Column
	// Client posts to hooks; it refuses private addresses.
	Client *http.Client
	// Backoff is the wait before each delivery attempt; Timeout bounds
	// one.
	Backoff []time.Duration
	Timeout time.Duration
	// Ctx ends when the daemon stops. Go runs fn in a goroutine that
	// shutdown waits for, recovering a panic in it; Safely runs fn and
	// recovers a panic in it.
	Ctx    context.Context
	Go     func(what string, fn func())
	Safely func(what string, fn func())
}

// Service delivers status page updates to hooks. Use New.
type Service struct {
	d      Deps
	queued egress.Queue[delivery]
}

// New is a Service on d.
func New(d Deps) *Service { return &Service{d: d} }

type config struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

type delivery struct {
	post apitypes.StatusHookPost
}

func (s *Service) aad(page int64, name string) secrets.AAD {
	return s.d.Sealed.AAD(strconv.FormatInt(page, 10), name)
}

// Seal is a hook's settings sealed for status_hooks.config: the URL it
// posts to and, for a webhook, the secret that signs its posts.
func (s *Service) Seal(page int64, name, url, secret string) ([]byte, error) {
	plain, err := json.Marshal(config{URL: url, Secret: secret})
	if err != nil {
		return nil, err
	}
	return s.d.Box.Seal(plain, s.aad(page, name))
}

// Test posts post to hook h once, without retries, and records how it
// went on the hook.
func (s *Service) Test(ctx context.Context, h store.StatusHook, post apitypes.StatusHookPost) error {
	err := s.send(ctx, h, post)
	if err != nil {
		s.failed(ctx, h.ID, err)
	} else {
		s.sent(ctx, h.ID)
	}
	return err
}

// Idle says whether no update waits to be posted.
func (s *Service) Idle() bool { return s.queued.Empty() }

// Posted queues update u of p's incident inc for each of p's hooks,
// when p is published.
func (s *Service) Posted(ctx context.Context, p store.StatusPage, inc store.StatusIncident, u store.StatusUpdate) {
	if !p.Published {
		return
	}
	hooks, err := s.d.Store.ListStatusHooks(ctx, p.ID)
	if err != nil {
		s.d.Log.Error("status pages: list hooks", "page", p.Slug, "err", err)
		return
	}
	if len(hooks) == 0 {
		return
	}
	full, err := s.d.Pages.Incident(ctx, inc)
	if err != nil {
		s.d.Log.Error("status pages: read an incident for its hooks", "incident", inc.PublicID, "err", err)
		return
	}
	pageURL := s.d.PageURL(ctx, p)
	post := apitypes.StatusHookPost{Event: "update", SentAt: now(), Page: apitypes.StatusHookPage{Title: p.Title, URL: pageURL},
		Incident: apitypes.StatusHookIncident{ID: inc.PublicID, Kind: apitypes.IncidentKind(inc.Kind), Title: inc.Title, State: apitypes.IncidentState(u.State),
			Components: status.Impacts(full.Impacts), StartsAt: inc.StartsAt, EndsAt: inc.EndsAt},
		Update: apitypes.StatusHookUpdateBody{State: apitypes.IncidentState(u.State), Message: u.Body, At: u.At}}
	if pageURL != "" {
		post.Incident.URL = pageURL + "/incidents/" + inc.PublicID
	}
	for _, h := range hooks {
		s.queue(h.ID, post)
	}
}

func (s *Service) queue(id int64, post apitypes.StatusHookPost) {
	start, full := s.queued.Add(id, delivery{post: post}, false)
	if full {
		s.failed(s.d.Ctx, id, errors.New("too many updates waiting to be posted; this one was dropped"))
		return
	}
	if !start {
		return
	}
	s.d.Go("posting to a status hook", func() {
		s.queued.SendAll(s.d.Ctx, id, func(d delivery) {
			s.d.Safely("posting to a status hook", func() { s.postWithRetries(id, d.post) })
		})
	})
}

func (s *Service) postWithRetries(id int64, post apitypes.StatusHookPost) {
	err := egress.Retry(s.d.Ctx, s.d.Backoff, func() error {
		h, err := s.d.Store.GetStatusHookByID(s.d.Ctx, id)
		if err != nil {
			return egress.ErrGone
		}
		return s.send(s.d.Ctx, h, post)
	})
	switch {
	case err == nil:
		s.sent(s.d.Ctx, id)
	case errors.Is(err, egress.ErrGone) || s.d.Ctx.Err() != nil:
	default:
		s.d.Log.Warn("status pages: hook delivery failed", "hook", id, "err", err)
		s.failed(s.d.Ctx, id, err)
	}
}

func (s *Service) send(ctx context.Context, h store.StatusHook, post apitypes.StatusHookPost) error {
	plain, err := s.d.Box.Open(h.Config, s.aad(h.PageID, h.Name))
	if err != nil {
		return fmt.Errorf("open hook settings: %w", err)
	}
	var cfg config
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.d.Timeout)
	defer cancel()
	switch apitypes.StatusHookKind(h.Kind) {
	case apitypes.HookWebhook:
		body, err := json.Marshal(post)
		if err != nil {
			return err
		}
		return egress.Post(ctx, s.d.Client, cfg.URL, body, map[string]string{channels.SignatureHeader: channels.SignWebhook(cfg.Secret, time.Now(), body), "Dock-Event": "status." + post.Event}, nil)
	case apitypes.HookSlack:
		body, err := json.Marshal(map[string]string{"text": text(post, true)})
		if err != nil {
			return err
		}
		return egress.Post(ctx, s.d.Client, cfg.URL, body, nil, nil)
	case apitypes.HookDiscord:

		body, err := json.Marshal(map[string]any{"content": clip(text(post, false), 1990), "allowed_mentions": map[string][]string{"parse": {}}})
		if err != nil {
			return err
		}
		return egress.Post(ctx, s.d.Client, cfg.URL, body, nil, nil)
	}
	return fmt.Errorf("unknown hook kind %q", h.Kind)
}

var states = map[apitypes.IncidentState]string{
	apitypes.IncidentInvestigating: "Investigating", apitypes.IncidentIdentified: "Identified", apitypes.IncidentMonitoring: "Monitoring",
	apitypes.IncidentResolved: "Resolved", apitypes.MaintenanceScheduled: "Scheduled", apitypes.MaintenanceInProgress: "In progress",
	apitypes.MaintenanceCompleted: "Completed", apitypes.MaintenanceCancelled: "Cancelled",
}

func text(post apitypes.StatusHookPost, slack bool) string {
	esc := func(s string) string { return s }
	if slack {
		esc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	}
	var b strings.Builder
	what := "Incident"
	if post.Incident.Kind == apitypes.KindMaintenance {
		what = "Maintenance"
	}
	fmt.Fprintf(&b, "%s on %s: %s (%s)\n", what, esc(post.Page.Title), esc(post.Incident.Title), states[post.Update.State])
	if post.Incident.Kind == apitypes.KindMaintenance && post.Incident.EndsAt != nil {
		fmt.Fprintf(&b, "%s to %s UTC\n", post.Incident.StartsAt.UTC().Format("Mon 2 Jan 15:04"), post.Incident.EndsAt.UTC().Format("15:04"))
	}
	if len(post.Incident.Components) > 0 {
		names := make([]string, len(post.Incident.Components))
		for i, im := range post.Incident.Components {
			names[i] = im.Component
		}
		b.WriteString("Affects " + esc(strings.Join(names, ", ")) + "\n")
	}
	b.WriteString(esc(post.Update.Message))
	if post.Incident.URL != "" {
		b.WriteString("\n" + post.Incident.URL)
	}
	return b.String()
}

func (s *Service) sent(ctx context.Context, id int64) {
	if err := s.d.Store.SetStatusHookSent(ctx, store.SetStatusHookSentParams{LastSentAt: new(now()), ID: id}); err != nil {
		s.d.Log.Error("status pages: record a hook delivery", "err", err)
	}
}

func (s *Service) failed(ctx context.Context, id int64, cause error) {
	if err := s.d.Store.SetStatusHookFailed(ctx, store.SetStatusHookFailedParams{LastError: clip(cause.Error(), 500), LastErrorAt: new(now()), ID: id}); err != nil {
		s.d.Log.Error("status pages: record a hook delivery", "err", err)
	}
}

func now() time.Time { return time.Now().UTC() }

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
