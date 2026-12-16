package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/mail"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/version"
)

// Notification channels (ADR 0020). An org's admins add channels for its
// alerts, operators channels for the platform's (ADR 0062): a generic webhook
// (JSON, HMAC-signed), a Slack-compatible incoming webhook, a Discord
// webhook, Pushover, email over SMTP, or the org's phones (phones.go). A channel gets alerts at or above its minimum severity when they
// open, escalate, repeat (ADR 0097) and resolve, and a reminder every
// renotify_minutes while one stays open. Each channel's notifications are
// sent in order by a goroutine that runs while it has some queued. It
// first waits groupWindow, then sends what is queued as one group (ADR
// 0097): a Slack, Discord or Pushover channel gets one message listing
// every alert, a phone channel one push per phone (grouped), a webhook one POST per notification as before. Each delivery is retried with
// backoff (deliveryBackoff, longer when the receiver asks with
// Retry-After; never after an answer retrying can't change,
// deliveryError.final); the outcome is kept on the channel, so failures
// show in `dock alerts channel list` and the UI. Queues live in memory
// only: a daemon that stops gives what a channel still has queued one
// last attempt (flushGroup), so a restart or an update inside the grouping
// window or a retry's wait loses nothing; a daemon that is killed drops
// it. Email channels queue a mail per notification in Dock's outbox at
// once (email_channels.go): they aren't grouped.

var deliveryBackoff = []time.Duration{0, 10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute}

const maxRetryAfter = 15 * time.Minute

var groupWindow = 10 * time.Second

const closeFlush = 5 * time.Second

const (
	maxQueued = 32

	deliveryTimeout = 15 * time.Second

	defaultRenotify = 240
	// SignatureHeader carries a webhook delivery's signature:
	// t=<unix seconds>,v1=<hex HMAC-SHA256 of "<t>.<body>">.
	SignatureHeader = "Dock-Signature"
)

// channelConfig is a channel's sealed settings. An email channel holds
// only its recipients (To); Dock's email server sends (ADR 0079). SMTP is
// an email channel's own server from before, moved on start
// (moveEmailChannels).
type channelConfig struct {
	URL    string      `json:"url,omitempty"`
	Secret string      `json:"secret,omitempty"`
	To     []string    `json:"to,omitempty"`
	SMTP   *legacySMTP `json:"smtp,omitempty"`

	User  string `json:"user,omitempty"`
	Token string `json:"token,omitempty"`
	Chat  string `json:"chat,omitempty"`
}

// legacySMTP is an email channel's own SMTP server, as channels stored it
// before Dock had one (ADR 0020).
type legacySMTP struct {
	Host     string   `json:"host"`
	Port     int      `json:"port,omitempty"`
	Username string   `json:"username,omitempty"`
	Password string   `json:"password,omitempty"`
	From     string   `json:"from"`
	To       []string `json:"to"`
}

func (c *Core) notify(ctx context.Context, a store.Alert, event string, now time.Time) {
	var to []store.AlertChannel
	if event == "resolved" {
		told, err := c.store.ListNoticedChannels(ctx, a.ID)
		if err != nil {
			c.log.Error("alerts: list notices", "err", err)
			return
		}
		if len(told) > 0 {
			if err := c.store.DeleteAlertNotices(ctx, a.ID); err != nil {
				c.log.Error("alerts: delete notices", "err", err)
			}
		}
		to = told
	} else {
		channels, err := c.store.ListAlertChannels(ctx, alerts.OrgOf(a))
		if err != nil {
			c.log.Error("alerts: list channels", "err", err)
			return
		}
		for _, ch := range channels {
			if alerts.SeverityRank(apitypes.AlertSeverity(a.Severity)) < alerts.SeverityRank(apitypes.AlertSeverity(ch.MinSeverity)) {
				continue
			}
			if err := c.store.AddAlertNotice(ctx, store.AddAlertNoticeParams{AlertID: a.ID, ChannelID: ch.ID, NotifiedAt: now.Unix()}); err != nil {
				c.log.Error("alerts: record notice", "err", err)
			}
			to = append(to, ch)
		}
	}
	n := apitypes.AlertNotification{Event: event, Alert: alerts.ToAPI(a), SentAt: now.UTC()}
	for _, ch := range to {
		c.deliver(ch, n)
	}
}

func (c *Core) remind(ctx context.Context, now time.Time) {
	open := c.alerting.Find(nil)
	byID := make(map[int64]store.Alert, len(open))
	for _, a := range open {
		byID[a.ID] = a
	}
	if len(byID) == 0 {
		return
	}
	due, err := c.store.ListDueReminders(ctx, now.Unix())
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
		if err := c.store.AddAlertNotice(ctx, store.AddAlertNoticeParams{AlertID: a.ID, ChannelID: ch.ID, NotifiedAt: now.Unix()}); err != nil {
			c.log.Error("alerts: record notice", "err", err)
			continue
		}
		c.deliver(ch, apitypes.AlertNotification{Event: "reminder", Alert: alerts.ToAPI(a), SentAt: now.UTC()})
	}
}

type deliveryQueue[T any] struct {
	mu     sync.Mutex
	queues map[int64][]T
}

type outbox = deliveryQueue[apitypes.AlertNotification]

func (q *deliveryQueue[T]) add(id int64, item T, keep bool) (start, full bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.queues == nil {
		q.queues = map[int64][]T{}
	}
	cur, running := q.queues[id]
	if len(cur) >= maxQueued && !keep {
		return false, true
	}
	q.queues[id] = append(cur, item)
	return !running, false
}

func (q *deliveryQueue[T]) sendAll(ctx context.Context, id int64, send func(T)) {
	for {
		q.mu.Lock()
		cur := q.queues[id]
		if len(cur) == 0 || ctx.Err() != nil {
			delete(q.queues, id)
			q.mu.Unlock()
			return
		}
		item := cur[0]
		q.mu.Unlock()
		send(item)
		q.mu.Lock()
		q.queues[id] = q.queues[id][1:]
		q.mu.Unlock()
	}
}

func (q *deliveryQueue[T]) sendGroups(ctx context.Context, id int64, send func([]T) (done int)) (left []T) {
	for {
		q.mu.Lock()
		cur := q.queues[id]
		if len(cur) == 0 || ctx.Err() != nil {
			delete(q.queues, id)
			q.mu.Unlock()
			return cur
		}
		group := append([]T(nil), cur...)
		q.mu.Unlock()
		done := send(group)
		q.mu.Lock()
		q.queues[id] = q.queues[id][done:]
		q.mu.Unlock()
	}
}

var errGone = errors.New("removed meanwhile")

func (c *Core) withRetries(attempt func() error) error {
	var err error
	var after time.Duration
	for _, wait := range deliveryBackoff {
		if wait > 0 {
			wait = max(wait, after)
			t := time.NewTimer(wait)
			select {
			case <-c.ctx.Done():
				t.Stop()
				return c.ctx.Err()
			case <-t.C:
			}
		}
		if err = attempt(); err == nil || errors.Is(err, errGone) || c.ctx.Err() != nil {
			return err
		}
		after = 0
		if de, ok := errors.AsType[*deliveryError](err); ok {
			if de.final() {
				return err
			}
			after = min(de.retryAfter, maxRetryAfter)
		}
	}
	return err
}

type deliveryError struct {
	status int

	retryAfter time.Duration

	answer, msg string
}

func (e *deliveryError) Error() string { return e.msg }

func (e *deliveryError) final() bool {
	return e.status/100 == 4 && e.status != http.StatusRequestTimeout && e.status != http.StatusTooManyRequests
}

// deliver queues n for ch and starts the channel's sender if it isn't
// running. A channel with maxQueued notifications waiting (it has been
// failing for a while) drops new ones and records that, except a
// resolution: the channel would show the alert open for good, and
// resolutions are bounded by the alerts it was told about (ADR 0097).
// The sender waits groupWindow before its first send, so alerts raised
// together go out as one group (sendGroup). When the daemon stops, what
// is still queued (held by the window, or between retries) gets one last
// attempt (flushGroup). Email goes to Dock's outbox at once, ungrouped.
func (c *Core) deliver(ch store.AlertChannel, n apitypes.AlertNotification) {
	if apitypes.AlertChannelKind(ch.Kind) == apitypes.ChannelEmail {
		c.mailChannel(c.ctx, ch, n)
		return
	}
	start, full := c.alerts.outbox.add(ch.ID, n, n.Event == "resolved")
	if full {
		c.channelFailed(c.ctx, ch.ID, errors.New("too many notifications waiting to be sent; this one was dropped"))
		return
	}
	if !start {
		return
	}
	c.wg.Add(1)
	c.goCaught("sending alert notifications", func() {
		defer c.wg.Done()
		if groupWindow > 0 {

			t := time.NewTimer(groupWindow)
			select {
			case <-c.ctx.Done():
				t.Stop()
			case <-t.C:
			}
		}

		left := c.alerts.outbox.sendGroups(c.ctx, ch.ID, func(group []apitypes.AlertNotification) int {

			done := len(group)
			c.safely("sending alert notifications", func() { done = c.sendGroup(ch, group) })
			return done
		})
		c.safely("sending alert notifications", func() { c.flushGroup(ch, left) })
	})
}

func (c *Core) flushGroup(ch store.AlertChannel, left []apitypes.AlertNotification) {
	if len(left) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), closeFlush)
	defer cancel()
	cur, err := c.store.GetAlertChannelByID(ctx, ch.ID)
	if store.IsNotFound(err) {
		return
	}
	sent := 0
	switch {
	case err != nil:
	case grouped(apitypes.AlertChannelKind(cur.Kind)):
		var cfg channelConfig
		if cfg, err = c.openChannel(cur); err == nil {
			if err = c.postGroup(ctx, cur, cfg, left); err == nil {
				sent = len(left)
			}
		}
	default:
		for _, n := range left {
			if err = c.send(ctx, cur, n); err != nil {
				break
			}
			sent++
		}
	}
	if err == nil {
		return
	}
	c.log.Warn("alerts: not sent before stopping", "channel", ch.Name, "notifications", len(left)-sent, "err", err)

	c.channelFailed(ctx, ch.ID, fmt.Errorf("%d notifications weren't sent, because Dock stopped: %s", len(left)-sent, err.Error()))
}

func (c *Core) sendGroup(ch store.AlertChannel, group []apitypes.AlertNotification) (done int) {
	if !grouped(apitypes.AlertChannelKind(ch.Kind)) {
		for i, n := range group {
			if c.unsent(c.sendWithRetries(ch.ID, n)) {
				return i
			}
		}
		return len(group)
	}
	err := c.withRetries(func() error {
		cur, err := c.store.GetAlertChannelByID(c.ctx, ch.ID)
		if err != nil {
			return errGone
		}
		cfg, err := c.openChannel(cur)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(c.ctx, deliveryTimeout)
		defer cancel()
		return c.postGroup(ctx, cur, cfg, group)
	})
	c.recordDelivery(ch.ID, group[0].Alert.Title, err)
	if c.unsent(err) {
		return 0
	}
	return len(group)
}

func (c *Core) unsent(err error) bool { return err != nil && c.ctx.Err() != nil }

func (c *Core) sendWithRetries(id int64, n apitypes.AlertNotification) error {
	err := c.withRetries(func() error {
		ch, err := c.store.GetAlertChannelByID(c.ctx, id)
		if err != nil {
			return errGone
		}
		return c.send(c.ctx, ch, n)
	})
	c.recordDelivery(id, n.Alert.Title, err)
	return err
}

func (c *Core) recordDelivery(id int64, title string, err error) {
	switch {
	case err == nil:
		c.channelSent(c.ctx, id)
	case errors.Is(err, errGone) || c.ctx.Err() != nil:
	default:
		c.log.Warn("alerts: delivery failed", "channel", id, "alert", title, "err", err)
		c.channelFailed(c.ctx, id, err)
	}
}

func (c *Core) channelSent(ctx context.Context, id int64) {
	if err := c.store.SetAlertChannelSent(ctx, store.SetAlertChannelSentParams{LastSentAt: new(now()), ID: id}); err != nil {
		c.log.Error("alerts: record delivery", "err", err)
	}
	c.connectionWorks(ctx, channelAlertKey(id))
}

func (c *Core) channelFailed(ctx context.Context, id int64, cause error) {
	msg := cause.Error()
	de, final := errors.AsType[*deliveryError](cause)
	final = final && de.final()
	var ch store.AlertChannel
	if final {
		var err error
		if ch, err = c.store.GetAlertChannelByID(ctx, id); err != nil {
			return
		}
		msg = brokenText(apitypes.AlertChannelKind(ch.Kind), de)
	}
	if err := c.store.SetAlertChannelFailed(ctx, store.SetAlertChannelFailedParams{LastError: clip(msg, 500), LastErrorAt: new(now()), ID: id}); err != nil {
		c.log.Error("alerts: record delivery", "err", err)
	}
	if !final {
		return
	}
	command := "dock alerts channel test " + ch.Name
	if ch.OrgID == nil {
		command += " --platform"
	}
	c.connectionFailedIn(ctx, channelOrg(ch), channelAlertKey(id), "alert_channel:"+ch.Name,
		"Alert channel "+ch.Name+" is broken", msg, command)

	if _, err := c.store.GetAlertChannelByID(ctx, id); store.IsNotFound(err) {
		c.connectionWorks(ctx, channelAlertKey(id))
	}
}

func channelAlertKey(id int64) string { return "alert_channel:" + strconv.FormatInt(id, 10) }

func channelOrg(ch store.AlertChannel) int64 {
	if ch.OrgID == nil {
		return 0
	}
	return *ch.OrgID
}

func brokenText(kind apitypes.AlertChannelKind, de *deliveryError) string {
	switch {
	case kind == apitypes.ChannelDiscord && de.status == http.StatusNotFound:
		return fmt.Sprintf("Discord says this webhook no longer exists (404 %s). Nothing reaches the channel: remove it and add it again with a new webhook URL.", de.answer)
	case kind == apitypes.ChannelPhone:
		return fmt.Sprintf("Expo's push service refused the pushes (%d %s). Nothing reaches the phones until it accepts them again.", de.status, de.answer)
	case kind == apitypes.ChannelTelegram && de.status == http.StatusUnauthorized:
		return fmt.Sprintf("Telegram refused the bot's token (401 %s). Nothing reaches the channel: remove it and add it again with the bot's current token from @BotFather.", de.answer)
	case kind == apitypes.ChannelTelegram:
		return fmt.Sprintf("Telegram refused the message (%d %s). Nothing reaches the channel: check that the chat ID is right and the bot is still in the chat, then remove the channel and add it again.", de.status, de.answer)
	case kind == apitypes.ChannelNtfy && (de.status == http.StatusUnauthorized || de.status == http.StatusForbidden):
		return fmt.Sprintf("The ntfy server refused to publish to the topic (%d %s). Nothing reaches the channel: remove it and add it again with an access token that may write to the topic.", de.status, de.answer)
	case kind == apitypes.ChannelPushover:
		return fmt.Sprintf("Pushover refused the channel's keys (%d %s). Nothing reaches the channel: remove it and add it again with the right user key and application token.", de.status, de.answer)
	case kind == apitypes.ChannelSlack && de.status == http.StatusNotFound:
		return fmt.Sprintf("Slack says this webhook no longer exists (404 %s). Nothing reaches the channel: remove it and add it again with a new webhook URL.", de.answer)
	case kind == apitypes.ChannelSlack && de.status == http.StatusGone:
		return fmt.Sprintf("Slack says the webhook's Slack channel is archived (410 %s). Nothing reaches the channel: unarchive it in Slack, or remove the channel and add it again with a new webhook URL.", de.answer)
	}
	return fmt.Sprintf("The channel's URL answered %d %s: %s. Sending again can't change that, so nothing reaches the channel: fix the receiver, or remove the channel and add it again with the right URL.",
		de.status, http.StatusText(de.status), de.answer)
}

func (c *Core) send(ctx context.Context, ch store.AlertChannel, n apitypes.AlertNotification) error {
	cfg, err := c.openChannel(ch)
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

		return c.alerts.post(ctx, ch.OrgID != nil, cfg.URL, body, map[string]string{
			SignatureHeader: signWebhook(cfg.Secret, time.Now(), body), "Dock-Event": n.Event,
		})
	case apitypes.ChannelSlack, apitypes.ChannelDiscord, apitypes.ChannelPushover, apitypes.ChannelTelegram, apitypes.ChannelNtfy, apitypes.ChannelPhone:
		return c.postGroup(ctx, ch, cfg, []apitypes.AlertNotification{n})
	case apitypes.ChannelEmail:
		subject, text := emailText(n)
		return c.sendNow(ctx, mailAddresses(cfg.To), mail.Content{Subject: subject, Text: text})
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

func (c *Core) postGroup(ctx context.Context, ch store.AlertChannel, cfg channelConfig, group []apitypes.AlertNotification) error {
	switch apitypes.AlertChannelKind(ch.Kind) {
	case apitypes.ChannelDiscord:
		return c.postDiscord(ctx, ch, cfg, group)
	case apitypes.ChannelPushover:
		return c.postPushover(ctx, ch, cfg, group)
	case apitypes.ChannelTelegram:
		return c.postTelegram(ctx, ch, cfg, group)
	case apitypes.ChannelNtfy:
		return c.postNtfy(ctx, ch, cfg, group)
	case apitypes.ChannelPhone:
		return c.postPhones(ctx, ch, group)
	default:
		return c.postSlack(ctx, ch, cfg, group)
	}
}

func (c *Core) postSlack(ctx context.Context, ch store.AlertChannel, cfg channelConfig, group []apitypes.AlertNotification) error {
	texts := make([]string, 0, len(group)+1)
	if len(group) > 1 {
		texts = append(texts, strconv.Itoa(len(group))+" alerts")
	}
	link := c.alertLinks(ctx, ch.OrgID)
	for _, n := range group {
		texts = append(texts, slackText(n, link(n.Alert)))
	}
	body, err := json.Marshal(map[string]string{"text": strings.Join(texts, "\n\n")})
	if err != nil {
		return err
	}
	return c.alerts.post(ctx, ch.OrgID != nil, cfg.URL, body, nil)
}

const discordLimit = 2000

func (c *Core) postDiscord(ctx context.Context, ch store.AlertChannel, cfg channelConfig, group []apitypes.AlertNotification) error {
	link := c.alertLinks(ctx, ch.OrgID)
	texts := make([]string, len(group))
	for i, n := range group {
		texts[i] = discordText(n, link(n.Alert))
	}
	var msg discordMessage
	msg.Content = joinFitting(texts, "\n\n", discordLimit)
	msg.AllowedMentions.Parse = []string{}
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return c.alerts.post(ctx, ch.OrgID != nil, discordWait(cfg.URL), body, nil)
}

func discordWait(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set("wait", "true")
	u.RawQuery = q.Encode()
	return u.String()
}

type discordMessage struct {
	Content         string `json:"content"`
	AllowedMentions struct {
		Parse []string `json:"parse"`
	} `json:"allowed_mentions"`
}

func discordText(n apitypes.AlertNotification, link string) string {
	text := headline(n)
	if n.Alert.Message != "" && n.Event != "resolved" {
		text += "\n" + n.Alert.Message
	}
	text = discordEscaper.Replace(text)
	if n.Alert.Command != "" && n.Event != "resolved" {
		text += "\n`" + strings.ReplaceAll(n.Alert.Command, "`", "'") + "`"
	}
	if link != "" {
		text += "\n[Open in Dock](<" + link + ">)"
	}
	return text
}

var discordEscaper = strings.NewReplacer(
	`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`,
	">", `\>`, "<", `\<`, "[", `\[`, "]", `\]`, "#", `\#`, "@", "@\u200b",
)

const defaultPushoverURL = "https://api.pushover.net/1/messages.json"

const (
	pushoverTitleLimit   = 250
	pushoverMessageLimit = 1024
)

type pushoverMessage struct {
	Token    string `json:"token"`
	User     string `json:"user"`
	Title    string `json:"title"`
	Message  string `json:"message"`
	Priority int    `json:"priority"`
	URL      string `json:"url,omitempty"`
	URLTitle string `json:"url_title,omitempty"`
}

func (c *Core) postPushover(ctx context.Context, ch store.AlertChannel, cfg channelConfig, group []apitypes.AlertNotification) error {
	msg := pushoverMessage{Token: cfg.Token, User: cfg.User}
	var lines []string
	first := group[0]
	if len(group) == 1 {
		msg.Title = clip(headline(first), pushoverTitleLimit-1)
		if first.Alert.Message != "" && first.Event != "resolved" {
			lines = append(lines, first.Alert.Message)
		}
		if first.Alert.Command != "" && first.Event != "resolved" {
			lines = append(lines, first.Alert.Command)
		}
		if len(lines) == 0 {
			lines = append(lines, first.Alert.Title)
		}
	} else {
		msg.Title = strconv.Itoa(len(group)) + " alerts"
		for _, n := range group {
			lines = append(lines, headline(n))
		}
		first.Alert = apitypes.Alert{}
	}
	msg.Message = joinFitting(lines, "\n", pushoverMessageLimit)
	for _, n := range group {
		if n.Alert.Severity == apitypes.SeverityCritical && n.Event != "resolved" && n.Event != "test" {
			msg.Priority = 1
		}
	}
	if link := c.alertLinks(ctx, ch.OrgID)(first.Alert); link != "" {
		msg.URL, msg.URLTitle = link, "Open in Dock"
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return c.alerts.post(ctx, ch.OrgID != nil, c.alerts.pushoverURL, body, nil)
}

func joinFitting(texts []string, sep string, limit int) string {
	if all := strings.Join(texts, sep); utf8.RuneCountInString(all) <= limit {
		return all
	}
	more := func(kept int) string { return sep + "and " + strconv.Itoa(len(texts)-kept) + " more" }
	for kept := len(texts) - 1; kept > 0; kept-- {
		out := strings.Join(texts[:kept], sep) + more(kept)
		if utf8.RuneCountInString(out) <= limit {
			return out
		}
	}
	if len(texts) == 1 {
		return clip(texts[0], limit-1)
	}
	tail := more(1)
	return clip(texts[0], limit-1-utf8.RuneCountInString(tail)) + tail
}

func signWebhook(secret string, at time.Time, body []byte) string {
	t := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(t))
	mac.Write([]byte("."))
	mac.Write(body)
	return "t=" + t + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

func newChannelClient(g *egressGuard) *http.Client {
	return &http.Client{
		Timeout:       deliveryTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: deliveryTimeout, Control: g.control}).DialContext,
			TLSHandshakeTimeout: deliveryTimeout,
			DisableKeepAlives:   true,
		},
	}
}

// AllowLoopbackAlertChannels lets alert channels deliver to this server's
// own addresses, which they never may in production (egressGuard.addrErr).
// For tests whose receivers listen on 127.0.0.1.
func (c *Core) AllowLoopbackAlertChannels(allow bool) {
	c.alerts.guard.loopback.Store(allow)
	c.alerts.orgGuard.loopback.Store(allow)
}

// guardFor is the guard of an org's channels or hooks (org) or the
// platform's: only the operator's may reach private addresses, where a
// homelab's ntfy lives (ADR 0020); an org admin's would reach the LAN and
// other orgs' containers past the app firewall.
func (e *alertEngine) guardFor(org bool) (*egressGuard, *http.Client) {
	if org {
		return &e.orgGuard, e.orgClient
	}
	return &e.guard, e.client
}

func (e *alertEngine) post(ctx context.Context, org bool, target string, body []byte, headers map[string]string) error {
	return e.postFor(ctx, org, target, body, headers, nil)
}

// postFor is post that decodes a JSON answer into answer, unless nil.
func (e *alertEngine) postFor(ctx context.Context, org bool, target string, body []byte, headers map[string]string, answer any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "dock/"+version.Version)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	_, client := e.guardFor(org)
	resp, err := client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return fmt.Errorf("POST to the channel's URL: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		answer := strings.TrimSpace(string(snippet))
		de := &deliveryError{status: resp.StatusCode, answer: answer, msg: fmt.Sprintf("the channel's URL answered %s: %s", resp.Status, answer)}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			de.retryAfter = time.Duration(s) * time.Second
		}
		return de
	}
	if answer != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(answer); err != nil {
			return fmt.Errorf("read the channel's answer: %w", err)
		}
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

// headline is a notification's one-line summary. An alert whose
// condition occurred more than once says so (ADR 0097).
func headline(n apitypes.AlertNotification) string {
	a := n.Alert
	times := ""
	if a.Count > 1 {
		times = " (" + strconv.FormatInt(a.Count, 10) + " times)"
	}
	switch n.Event {
	case "resolved":
		if a.Count > 1 {
			times = " (happened " + strconv.FormatInt(a.Count, 10) + " times)"
		}
		return "[resolved] " + a.Title + times
	case "reminder":
		return "[" + string(a.Severity) + ", still open] " + a.Title + times
	case "repeated":
		return "[" + string(a.Severity) + ", again] " + a.Title + times
	case "test":
		return "[test] " + a.Title
	}
	return "[" + string(a.Severity) + "] " + a.Title + times
}

func slackText(n apitypes.AlertNotification, link string) string {
	text := headline(n)
	if n.Alert.Message != "" && n.Event != "resolved" {
		text += "\n" + n.Alert.Message
	}
	if n.Alert.Command != "" && n.Event != "resolved" {
		text += "\n`" + n.Alert.Command + "`"
	}
	text = slackEscaper.Replace(text)
	if link != "" {
		text += "\n<" + slackEscaper.Replace(link) + "|Open in Dock>"
	}
	return text
}

func (c *Core) alertLinks(ctx context.Context, org *int64) func(apitypes.Alert) string {
	ui := c.uiURL()
	switch {
	case ui == "":
		return func(apitypes.Alert) string { return "" }
	case org == nil:
		return func(a apitypes.Alert) string {
			if a.Server != "" {
				return ui + "/console/servers/" + url.PathEscape(a.Server)
			}
			return ui + "/console/alerts"
		}
	}
	o, err := c.store.GetOrg(ctx, *org)
	if err != nil {
		return func(apitypes.Alert) string { return "" }
	}
	return func(a apitypes.Alert) string { return orgAlertLink(ui+"/"+url.PathEscape(o.Slug), a) }
}

func orgAlertLink(base string, a apitypes.Alert) string {
	if a.Project == "" || a.Environment == "" || a.Service == "" {
		return base + "/alerts"
	}
	base += "/" + url.PathEscape(a.Project) + "/" + url.PathEscape(a.Environment) + "/" + url.PathEscape(a.Service)
	if a.Target != nil && a.Target.Release != 0 {
		return base + "/releases/" + strconv.FormatInt(a.Target.Release, 10)
	}
	return base
}

var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func emailText(n apitypes.AlertNotification) (subject, text string) {
	a := n.Alert
	var b strings.Builder
	b.WriteString(a.Title + "\n\n")
	if a.Message != "" {
		b.WriteString(a.Message + "\n\n")
	}
	if a.Command != "" && a.ResolvedAt == nil {
		b.WriteString("More: " + a.Command + "\n\n")
	}
	for _, kv := range [][2]string{{"Project", a.Project}, {"Environment", a.Environment}, {"Service", a.Service}, {"Server", a.Server}} {
		if kv[1] != "" {
			b.WriteString(kv[0] + ": " + kv[1] + "\n")
		}
	}
	if a.Count > 1 {
		b.WriteString("Happened: " + strconv.FormatInt(a.Count, 10) + " times\n")
	}
	b.WriteString("Opened: " + a.OpenedAt.UTC().Format(time.RFC1123) + "\n")
	if a.ResolvedAt != nil {
		b.WriteString("Resolved: " + a.ResolvedAt.UTC().Format(time.RFC1123) + "\n")
	}
	b.WriteString("\nSee every open alert with `dock alerts`.\n")
	return "dock " + headline(n), b.String()
}

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

func (c *Core) openChannel(ch store.AlertChannel) (channelConfig, error) {
	var cfg channelConfig
	plain, err := c.box.Open(ch.Config, channelAAD(ch.OrgID, ch.Name))
	if err != nil {
		return cfg, fmt.Errorf("open channel settings: %w", err)
	}
	return cfg, json.Unmarshal(plain, &cfg)
}

func toChannel(ch store.AlertChannel) apitypes.AlertChannel {
	out := apitypes.AlertChannel{
		Name: ch.Name, Kind: apitypes.AlertChannelKind(ch.Kind), Target: ch.Target,
		MinSeverity: apitypes.AlertSeverity(ch.MinSeverity), RenotifyMinutes: int(ch.RenotifyMinutes),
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
	cfg, target, generated, err := c.alerts.channelSettings(req, !platform)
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
	plain, err := json.Marshal(cfg)
	if err != nil {
		return apitypes.CreatedAlertChannel{}, err
	}
	orgID := orgRef(org)
	sealed, err := c.box.Seal(plain, channelAAD(orgID, req.Name))
	if err != nil {
		return apitypes.CreatedAlertChannel{}, err
	}
	row, err := c.store.CreateAlertChannel(ctx, store.CreateAlertChannelParams{
		OrgID: orgID, Name: req.Name, Kind: string(req.Kind), Target: target, Config: sealed, MinSeverity: string(sev),
		RenotifyMinutes: int64(renotify), CreatedAt: now(),
	})
	if store.IsUnique(err) {
		return apitypes.CreatedAlertChannel{}, conflict("alert channel %q exists; remove it first to change it", req.Name)
	}
	if err != nil {
		return apitypes.CreatedAlertChannel{}, err
	}
	c.audit(ctx, channelAudit(a, org), "alert.channel_add", nil, nil, "alert channel "+req.Name,
		fmt.Sprintf("added %s alert channel %s to %s (%s and up)", req.Kind, req.Name, target, sev))
	out := apitypes.CreatedAlertChannel{Channel: toChannel(row), Secret: generated}
	if req.Kind == apitypes.ChannelEmail {
		if _, err := c.store.GetEmailSettings(ctx); store.IsNotFound(err) {
			out.Warning = emailNotSetUpWarning
		}
	}
	return out, nil
}

const emailNotSetUpWarning = "Email isn't set up on this Dock, so nothing reaches this channel yet. An operator sets it up with `dock email set` or the console's Email page; the channel then works as it is."

func (e *alertEngine) channelSettings(req apitypes.CreateAlertChannelRequest, org bool) (cfg channelConfig, target, generated string, err error) {
	guard, _ := e.guardFor(org)
	if req.Kind != apitypes.ChannelPushover && req.User != "" {
		return cfg, "", "", invalid("a user key is for pushover channels")
	}
	if req.Kind != apitypes.ChannelTelegram && req.Chat != "" {
		return cfg, "", "", invalid("a chat is for telegram channels")
	}
	if req.Token != "" && req.Kind != apitypes.ChannelPushover && req.Kind != apitypes.ChannelTelegram && req.Kind != apitypes.ChannelNtfy {
		return cfg, "", "", invalid("a token is for pushover, telegram and ntfy channels")
	}
	switch req.Kind {
	case apitypes.ChannelWebhook, apitypes.ChannelSlack, apitypes.ChannelDiscord:
		u, perr := url.Parse(req.URL)
		if req.URL == "" || perr != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return cfg, "", "", invalid("a %s channel needs --url, an http:// or https:// URL", req.Kind)
		}

		if req.Kind == apitypes.ChannelDiscord && u.Scheme != "https" {
			return cfg, "", "", invalid("a discord channel needs the webhook's https:// URL")
		}
		if len(req.To) > 0 {
			return cfg, "", "", invalid("recipients are for email channels")
		}

		if err := guard.hostErr(u.Hostname()); err != nil {
			return cfg, "", "", invalid("%v", err)
		}
		cfg.URL, target = req.URL, u.Scheme+"://"+u.Host
		if req.Kind == apitypes.ChannelWebhook {
			cfg.Secret = req.Secret
			if cfg.Secret == "" {
				b := make([]byte, 32)
				_, _ = rand.Read(b)
				cfg.Secret = hex.EncodeToString(b)
				generated = cfg.Secret
			}
		} else if req.Secret != "" {
			return cfg, "", "", invalid("only webhook channels are signed; %s channels take no secret", req.Kind)
		}
	case apitypes.ChannelPushover:
		if !pushoverKey.MatchString(req.User) || !pushoverKey.MatchString(req.Token) {
			return cfg, "", "", invalid("a pushover channel needs a user (or group) key and an application token, 30 letters and digits each, from pushover.net")
		}
		if req.URL != "" || req.Secret != "" || len(req.To) > 0 {
			return cfg, "", "", invalid("pushover channels take a user key and token, not a URL, secret or recipients")
		}
		cfg.User, cfg.Token = req.User, req.Token
		target = "pushover.net"
	case apitypes.ChannelTelegram:
		if !telegramToken.MatchString(req.Token) {
			return cfg, "", "", invalid("a telegram channel needs the bot's token from @BotFather, like 123456789:AA...")
		}
		if !telegramChat.MatchString(req.Chat) {
			return cfg, "", "", invalid("a telegram channel needs the chat's ID (a number, -100... for groups and channels) or a public channel's @name")
		}
		if req.URL != "" || req.Secret != "" || len(req.To) > 0 {
			return cfg, "", "", invalid("telegram channels take a bot token and a chat, not a URL, secret or recipients")
		}
		cfg.Token, cfg.Chat = req.Token, req.Chat
		target = "Telegram chat " + req.Chat
	case apitypes.ChannelNtfy:
		root, _, perr := splitNtfyURL(req.URL)
		if perr != nil {
			return cfg, "", "", perr
		}
		if req.Token != "" && !ntfyToken.MatchString(req.Token) {
			return cfg, "", "", invalid("an ntfy access token is one word of printable characters, like tk_...")
		}
		if req.Secret != "" || len(req.To) > 0 {
			return cfg, "", "", invalid("ntfy channels take a topic URL and an optional token, not a secret or recipients")
		}
		u, _ := url.Parse(root)
		if err := guard.hostErr(u.Hostname()); err != nil {
			return cfg, "", "", invalid("%v", err)
		}
		cfg.URL, cfg.Token = req.URL, req.Token
		target = u.Scheme + "://" + u.Host
	case apitypes.ChannelPhone:
		if !org {
			return cfg, "", "", invalid("phone channels are an organization's: the app signs in to organizations")
		}
		if req.URL != "" || req.Secret != "" || len(req.To) > 0 {
			return cfg, "", "", invalid("phone channels push to the members' phones; they take no URL, secret or recipients")
		}
		target = phonesTarget
	case apitypes.ChannelEmail:
		if len(req.To) == 0 {
			return cfg, "", "", invalid("an email channel needs at least one recipient")
		}
		if len(req.To) > maxChannelRecipients {
			return cfg, "", "", invalid("an email channel takes at most %d recipients; send to a list's address for more", maxChannelRecipients)
		}
		if req.URL != "" || req.Secret != "" {
			return cfg, "", "", invalid("email channels take recipients, not a URL or secret")
		}
		for _, addr := range req.To {
			a, perr := mail.ParseAddress(addr)
			if perr != nil {
				return cfg, "", "", invalid("%q is not an email address", addr)
			}
			cfg.To = append(cfg.To, a.Address)
		}
		target = strings.Join(cfg.To, ", ")
	default:
		return cfg, "", "", invalid("channel kind must be webhook, slack, discord, pushover, telegram, ntfy, email or phone")
	}
	return cfg, target, generated, nil
}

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
	c.connectionWorks(ctx, channelAlertKey(ch.ID))
	c.audit(ctx, channelAudit(a, org), "alert.channel_remove", nil, nil, "alert channel "+name, "removed alert channel "+name)
	return nil
}

var pushoverKey = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)

const maxChannelRecipients = 20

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
	if err := c.send(ctx, ch, n); err != nil {
		out.OK, out.Error = false, err.Error()
		c.channelFailed(ctx, ch.ID, err)
	} else {
		c.channelSent(ctx, ch.ID)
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

func channelAAD(org *int64, name string) secrets.AAD {
	if org == nil {
		return sealedAlertChannel.AAD(name)
	}
	return sealedAlertChannel.AAD(strconv.FormatInt(*org, 10) + "/" + name)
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
		plain, err := c.box.Open(ch.Config, channelAAD(nil, ch.Name))
		if err != nil {
			c.log.Error("alerts: copy a platform channel into an org", "channel", ch.Name, "org", org, "err", err)
			continue
		}
		sealed, err := c.box.Seal(plain, channelAAD(&org, ch.Name))
		if err != nil {
			return err
		}
		err = c.store.Tx(ctx, func(q *store.Queries) error {
			_, err := q.CreateAlertChannel(ctx, store.CreateAlertChannelParams{
				OrgID: &org, Name: ch.Name, Kind: ch.Kind, Target: ch.Target, Config: sealed, MinSeverity: ch.MinSeverity,
				RenotifyMinutes: ch.RenotifyMinutes, CreatedAt: now(),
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
