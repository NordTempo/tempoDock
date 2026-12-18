package channels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Notify sends an alert's change (opened, escalated, repeated, resolved)
// to the channels that get it: a resolution to those told about the
// alert, anything else to the alert's org's channels at or below its
// severity, which are recorded as told.
func (s *Service) Notify(ctx context.Context, a store.Alert, event string, now time.Time) {
	var to []store.AlertChannel
	if event == "resolved" {
		told, err := s.d.Store.ListNoticedChannels(ctx, a.ID)
		if err != nil {
			s.d.Log.Error("alerts: list notices", "err", err)
			return
		}
		if len(told) > 0 {
			if err := s.d.Store.DeleteAlertNotices(ctx, a.ID); err != nil {
				s.d.Log.Error("alerts: delete notices", "err", err)
			}
		}
		to = told
	} else {
		channels, err := s.d.Store.ListAlertChannels(ctx, alerts.OrgOf(a))
		if err != nil {
			s.d.Log.Error("alerts: list channels", "err", err)
			return
		}
		for _, ch := range channels {
			if alerts.SeverityRank(apitypes.AlertSeverity(a.Severity)) < alerts.SeverityRank(apitypes.AlertSeverity(ch.MinSeverity)) ||
				alerts.AboutErrors(apitypes.AlertKind(a.Kind)) && !ch.Errors {
				continue
			}
			if err := s.d.Store.AddAlertNotice(ctx, store.AddAlertNoticeParams{AlertID: a.ID, ChannelID: ch.ID, NotifiedAt: now.Unix()}); err != nil {
				s.d.Log.Error("alerts: record notice", "err", err)
			}
			to = append(to, ch)
		}
	}
	n := apitypes.AlertNotification{Event: event, Alert: alerts.ToAPI(a), SentAt: now.UTC()}
	for _, ch := range to {
		s.deliver(ch, n)
	}
}

// Remind sends a reminder of each open alert to the channels whose
// renotify_minutes passed since they were last told of it.
func (s *Service) Remind(ctx context.Context, now time.Time) {
	open := s.d.Alerts.Find(nil)
	byID := make(map[int64]store.Alert, len(open))
	for _, a := range open {
		byID[a.ID] = a
	}
	if len(byID) == 0 {
		return
	}
	due, err := s.d.Store.ListDueReminders(ctx, now.Unix())
	if err != nil {
		return
	}
	for _, d := range due {
		a, ok := byID[d.AlertID]
		if !ok || a.Kind == string(apitypes.AlertNewVulnerability) {
			// Vulnerabilities aren't reminded of: what stands is on the
			// Images page (ADR 0074).
			continue
		}
		ch := d.AlertChannel
		if alerts.AboutErrors(apitypes.AlertKind(a.Kind)) && !ch.Errors {
			continue
		}
		if err := s.d.Store.AddAlertNotice(ctx, store.AddAlertNoticeParams{AlertID: a.ID, ChannelID: ch.ID, NotifiedAt: now.Unix()}); err != nil {
			s.d.Log.Error("alerts: record notice", "err", err)
			continue
		}
		s.deliver(ch, apitypes.AlertNotification{Event: "reminder", Alert: alerts.ToAPI(a), SentAt: now.UTC()})
	}
}

// Busy says whether channel id has notifications queued or being sent.
func (s *Service) Busy(id int64) bool { return s.outbox.Busy(id) }

// Idle says whether no channel has notifications queued or being sent.
func (s *Service) Idle() bool { return s.outbox.Empty() }

// deliver queues n for ch and starts the channel's sender if it isn't
// running. A channel with egress.MaxQueued notifications waiting (it has
// been failing for a while) drops new ones and records that, except a
// resolution: the channel would show the alert open for good, and
// resolutions are bounded by the alerts it was told about (ADR 0097).
// The sender waits GroupWindow before its first send, so alerts raised
// together go out as one group (sendGroup). When the daemon stops, what
// is still queued (held by the window, or between retries) gets one last
// attempt (flush). Email goes to Dock's outbox at once, ungrouped.
func (s *Service) deliver(ch store.AlertChannel, n apitypes.AlertNotification) {
	ctx := s.d.Ctx
	if apitypes.AlertChannelKind(ch.Kind) == apitypes.ChannelEmail {
		s.d.Host.MailChannel(ctx, ch, n)
		return
	}
	start, full := s.outbox.Add(ch.ID, n, n.Event == "resolved")
	if full {
		s.Failed(ctx, ch.ID, errors.New("too many notifications waiting to be sent; this one was dropped"))
		return
	}
	if !start {
		return
	}
	s.d.Go("sending alert notifications", func() {
		if s.d.GroupWindow > 0 {
			t := time.NewTimer(s.d.GroupWindow)
			select {
			case <-ctx.Done():
				t.Stop()
			case <-t.C:
			}
		}
		left := s.outbox.SendGroups(ctx, ch.ID, func(group []apitypes.AlertNotification) int {
			done := len(group)
			s.d.Safely("sending alert notifications", func() { done = s.sendGroup(ch, group) })
			return done
		})
		s.d.Safely("sending alert notifications", func() { s.flush(ch, left) })
	})
}

func (s *Service) flush(ch store.AlertChannel, left []apitypes.AlertNotification) {
	if len(left) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.d.Ctx), closeFlush)
	defer cancel()
	cur, err := s.d.Store.GetAlertChannelByID(ctx, ch.ID)
	if store.IsNotFound(err) {
		return
	}
	sent := 0
	switch {
	case err != nil:
	case grouped(apitypes.AlertChannelKind(cur.Kind)):
		var cfg Config
		if cfg, err = s.Open(cur); err == nil {
			if err = s.postGroup(ctx, cur, cfg, left); err == nil {
				sent = len(left)
			}
		}
	default:
		for _, n := range left {
			if err = s.Send(ctx, cur, n); err != nil {
				break
			}
			sent++
		}
	}
	if err == nil {
		return
	}
	s.d.Log.Warn("alerts: not sent before stopping", "channel", ch.Name, "notifications", len(left)-sent, "err", err)
	s.Failed(ctx, ch.ID, fmt.Errorf("%d notifications weren't sent, because Dock stopped: %s", len(left)-sent, err.Error()))
}

func (s *Service) sendGroup(ch store.AlertChannel, group []apitypes.AlertNotification) (done int) {
	if !grouped(apitypes.AlertChannelKind(ch.Kind)) {
		for i, n := range group {
			if s.unsent(s.sendWithRetries(ch.ID, n)) {
				return i
			}
		}
		return len(group)
	}
	err := egress.Retry(s.d.Ctx, s.d.Backoff, func() error {
		cur, err := s.d.Store.GetAlertChannelByID(s.d.Ctx, ch.ID)
		if err != nil {
			return egress.ErrGone
		}
		cfg, err := s.Open(cur)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(s.d.Ctx, deliveryTimeout)
		defer cancel()
		return s.postGroup(ctx, cur, cfg, group)
	})
	s.record(ch.ID, group[0].Alert.Title, err)
	if s.unsent(err) {
		return 0
	}
	return len(group)
}

func (s *Service) unsent(err error) bool { return err != nil && s.d.Ctx.Err() != nil }

func (s *Service) sendWithRetries(id int64, n apitypes.AlertNotification) error {
	err := egress.Retry(s.d.Ctx, s.d.Backoff, func() error {
		ch, err := s.d.Store.GetAlertChannelByID(s.d.Ctx, id)
		if err != nil {
			return egress.ErrGone
		}
		return s.Send(s.d.Ctx, ch, n)
	})
	s.record(id, n.Alert.Title, err)
	return err
}

func (s *Service) record(id int64, title string, err error) {
	switch {
	case err == nil:
		s.Sent(s.d.Ctx, id)
	case errors.Is(err, egress.ErrGone) || s.d.Ctx.Err() != nil:
	default:
		s.d.Log.Warn("alerts: delivery failed", "channel", id, "alert", title, "err", err)
		s.Failed(s.d.Ctx, id, err)
	}
}

// Sent records that channel id delivered, resolving its connection alert.
func (s *Service) Sent(ctx context.Context, id int64) {
	if err := s.d.Store.SetAlertChannelSent(ctx, store.SetAlertChannelSentParams{LastSentAt: new(time.Now().UTC()), ID: id}); err != nil {
		s.d.Log.Error("alerts: record delivery", "err", err)
	}
	s.d.Alerts.Signal(ctx, alerts.Signal{Key: AlertKey(id), Resolve: true})
}

// Failed records why channel id didn't deliver. An answer sending again
// can't change (egress.Error.Final) raises the channel's connection
// alert (ADR 0062), saying what to do.
func (s *Service) Failed(ctx context.Context, id int64, cause error) {
	msg := cause.Error()
	de, final := errors.AsType[*egress.Error](cause)
	final = final && de.Final()
	var ch store.AlertChannel
	if final {
		var err error
		if ch, err = s.d.Store.GetAlertChannelByID(ctx, id); err != nil {
			return
		}
		msg = brokenText(apitypes.AlertChannelKind(ch.Kind), de)
	}
	if err := s.d.Store.SetAlertChannelFailed(ctx, store.SetAlertChannelFailedParams{LastError: clip(msg, 500), LastErrorAt: new(time.Now().UTC()), ID: id}); err != nil {
		s.d.Log.Error("alerts: record delivery", "err", err)
	}
	if !final || ctx.Err() != nil {
		return
	}
	command := "dock alerts channel test " + ch.Name
	var org int64
	if ch.OrgID == nil {
		command += " --platform"
	} else {
		org = *ch.OrgID
	}
	s.d.Alerts.Signal(ctx, alerts.Signal{
		Key: AlertKey(id), Kind: apitypes.AlertConnection, Severity: apitypes.SeverityWarning,
		Title: "Alert channel " + ch.Name + " is broken", Message: msg, Command: command,
		Target: &apitypes.AlertTarget{Connection: "alert_channel:" + ch.Name}, OrgID: org,
	})
	if _, err := s.d.Store.GetAlertChannelByID(ctx, id); store.IsNotFound(err) {
		s.d.Alerts.Signal(ctx, alerts.Signal{Key: AlertKey(id), Resolve: true})
	}
}

// AlertKey is the key of channel id's connection alert.
func AlertKey(id int64) string { return "alert_channel:" + strconv.FormatInt(id, 10) }

func brokenText(kind apitypes.AlertChannelKind, de *egress.Error) string {
	switch {
	case kind == apitypes.ChannelDiscord && de.Status == http.StatusNotFound:
		return fmt.Sprintf("Discord says this webhook no longer exists (404 %s). Nothing reaches the channel: remove it and add it again with a new webhook URL.", de.Answer)
	case kind == apitypes.ChannelPhone:
		return fmt.Sprintf("Expo's push service refused the pushes (%d %s). Nothing reaches the phones until it accepts them again.", de.Status, de.Answer)
	case kind == apitypes.ChannelTelegram && de.Status == http.StatusUnauthorized:
		return fmt.Sprintf("Telegram refused the bot's token (401 %s). Nothing reaches the channel: remove it and add it again with the bot's current token from @BotFather.", de.Answer)
	case kind == apitypes.ChannelTelegram:
		return fmt.Sprintf("Telegram refused the message (%d %s). Nothing reaches the channel: check that the chat ID is right and the bot is still in the chat, then remove the channel and add it again.", de.Status, de.Answer)
	case kind == apitypes.ChannelNtfy && (de.Status == http.StatusUnauthorized || de.Status == http.StatusForbidden):
		return fmt.Sprintf("The ntfy server refused to publish to the topic (%d %s). Nothing reaches the channel: remove it and add it again with an access token that may write to the topic.", de.Status, de.Answer)
	case kind == apitypes.ChannelPushover:
		return fmt.Sprintf("Pushover refused the channel's keys (%d %s). Nothing reaches the channel: remove it and add it again with the right user key and application token.", de.Status, de.Answer)
	case kind == apitypes.ChannelSlack && de.Status == http.StatusNotFound:
		return fmt.Sprintf("Slack says this webhook no longer exists (404 %s). Nothing reaches the channel: remove it and add it again with a new webhook URL.", de.Answer)
	case kind == apitypes.ChannelSlack && de.Status == http.StatusGone:
		return fmt.Sprintf("Slack says the webhook's Slack channel is archived (410 %s). Nothing reaches the channel: unarchive it in Slack, or remove the channel and add it again with a new webhook URL.", de.Answer)
	}
	return fmt.Sprintf("The channel's URL answered %d %s: %s. Sending again can't change that, so nothing reaches the channel: fix the receiver, or remove the channel and add it again with the right URL.",
		de.Status, http.StatusText(de.Status), de.Answer)
}

// Send sends n to ch once, without retries.
func (s *Service) Send(ctx context.Context, ch store.AlertChannel, n apitypes.AlertNotification) error {
	cfg, err := s.Open(ch)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	switch apitypes.AlertChannelKind(ch.Kind) {
	case apitypes.ChannelWebhook:
		body, err := json.Marshal(n)
		if err != nil {
			return err
		}
		return s.post(ctx, ch, cfg.URL, body, map[string]string{
			SignatureHeader: SignWebhook(cfg.Secret, time.Now(), body), "Dock-Event": n.Event,
		})
	case apitypes.ChannelSlack, apitypes.ChannelDiscord, apitypes.ChannelPushover, apitypes.ChannelTelegram, apitypes.ChannelNtfy, apitypes.ChannelPhone:
		return s.postGroup(ctx, ch, cfg, []apitypes.AlertNotification{n})
	case apitypes.ChannelEmail:
		subject, text := EmailText(n)
		return s.d.Host.SendMail(ctx, cfg.To, subject, text)
	}
	return fmt.Errorf("unknown channel kind %q", ch.Kind)
}

func grouped(kind apitypes.AlertChannelKind) bool {
	switch kind {
	case apitypes.ChannelSlack, apitypes.ChannelDiscord, apitypes.ChannelPushover, apitypes.ChannelTelegram, apitypes.ChannelNtfy, apitypes.ChannelPhone:
		return true
	default:
		return false
	}
}
