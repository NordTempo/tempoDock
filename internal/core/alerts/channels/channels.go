// Package channels sends alerts to their notification channels (ADR
// 0020). An org's admins add channels for its alerts, operators channels
// for the platform's (ADR 0062): a generic webhook (JSON, HMAC-signed), a
// Slack-compatible incoming webhook, a Discord webhook, Pushover,
// Telegram, ntfy, email, or the org's phones. A channel gets alerts at or
// above its minimum severity when they open, escalate, repeat (ADR 0097)
// and resolve, and a reminder every renotify_minutes while one stays
// open.
//
// Each channel's notifications are sent in order by a goroutine that runs
// while it has some queued. It first waits Deps.GroupWindow, then sends
// what is queued as one group (ADR 0097): a Slack, Discord, Pushover,
// Telegram or ntfy channel gets one message listing every alert, a phone
// channel one push per phone, a webhook one POST per notification. Each
// delivery is retried with backoff (Deps.Backoff, longer when the
// receiver asks with Retry-After; never after an answer retrying can't
// change, egress.Error.Final); the outcome is kept on the channel, so
// failures show in `dock alerts channel list` and the UI, and a channel
// that can't work raises a connection alert (ADR 0062). Queues live in
// memory only: a daemon that stops gives what a channel still has queued
// one last attempt (flush), so a restart or an update inside the grouping
// window or a retry's wait loses nothing; a daemon that is killed drops
// it. Email channels queue a mail per notification in Dock's email outbox
// at once (Host.MailChannel): they aren't grouped.
//
// Core authorizes and audits adding, removing and testing channels; a
// Service never sees an Actor.
package channels

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/mail"
	"github.com/NordTempo/tempoDock/internal/secrets"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Host is what the channels need from the rest of the daemon.
type Host interface {
	// MailChannel queues n for an email channel's recipients in Dock's
	// email outbox, recording a failure on the channel (Failed).
	MailChannel(ctx context.Context, ch store.AlertChannel, n apitypes.AlertNotification)
	// SendMail sends a mail through Dock's email server now.
	SendMail(ctx context.Context, to []string, subject, text string) error
	// PostPhones pushes a group to the phones of a phone channel's org.
	PostPhones(ctx context.Context, ch store.AlertChannel, group []apitypes.AlertNotification) error
	// UIURL is where the web UI is reached, "" when unknown: links in
	// notifications start there.
	UIURL() string
}

// Egress is a guard and a client that dials through it.
type Egress struct {
	Guard  *egress.Guard
	Client *http.Client
}

// Deps are what New needs.
type Deps struct {
	Store  *store.Store
	Log    *slog.Logger
	Host   Host
	Alerts *alerts.Service
	// Box and Sealed seal a channel's settings (ADR 0041).
	Box    *secrets.Box
	Sealed secrets.Column
	// Platform posts to the platform's channels, Org to orgs' channels,
	// which never reach private addresses (ADR 0062).
	Platform, Org Egress
	// Ctx is the daemon's life: senders stop with it, flushing what they
	// hold. Go starts a goroutine the daemon waits for on stopping, and
	// Safely runs work, both recovering a panic in it.
	Ctx    context.Context
	Go     func(what string, fn func())
	Safely func(what string, fn func())
	// Backoff is the wait before each delivery attempt; GroupWindow how
	// long a channel's sender waits before its first send.
	Backoff     []time.Duration
	GroupWindow time.Duration
	// PushoverURL and TelegramURL replace Pushover's and Telegram's APIs,
	// for tests.
	PushoverURL, TelegramURL string
}

// Service sends notifications to channels. Its methods are safe to call
// at once.
type Service struct {
	d      Deps
	outbox egress.Queue[apitypes.AlertNotification]
}

const (
	defaultPushoverURL = "https://api.pushover.net/1/messages.json"
	defaultTelegramURL = "https://api.telegram.org"
)

// New returns the channels' sender.
func New(d Deps) *Service {
	if d.PushoverURL == "" {
		d.PushoverURL = defaultPushoverURL
	}
	if d.TelegramURL == "" {
		d.TelegramURL = defaultTelegramURL
	}
	return &Service{d: d}
}

const (
	deliveryTimeout = 15 * time.Second
	closeFlush      = 5 * time.Second
	// SignatureHeader carries a webhook delivery's signature:
	// t=<unix seconds>,v1=<hex HMAC-SHA256 of "<t>.<body>">.
	SignatureHeader = "Dock-Signature"
	// PhonesTarget is a phone channel's target.
	PhonesTarget = "the members' phones"
)

// Config is a channel's sealed settings. An email channel holds only its
// recipients (To); Dock's email server sends (ADR 0079). SMTP is an email
// channel's own server from before, moved on start.
type Config struct {
	URL    string      `json:"url,omitempty"`
	Secret string      `json:"secret,omitempty"`
	To     []string    `json:"to,omitempty"`
	SMTP   *LegacySMTP `json:"smtp,omitempty"`

	User  string `json:"user,omitempty"`
	Token string `json:"token,omitempty"`
	Chat  string `json:"chat,omitempty"`
}

// LegacySMTP is an email channel's own SMTP server, as channels stored it
// before Dock had one (ADR 0020).
type LegacySMTP struct {
	Host     string   `json:"host"`
	Port     int      `json:"port,omitempty"`
	Username string   `json:"username,omitempty"`
	Password string   `json:"password,omitempty"`
	From     string   `json:"from"`
	To       []string `json:"to"`
}

// Open reads ch's sealed settings.
func (s *Service) Open(ch store.AlertChannel) (Config, error) {
	var cfg Config
	plain, err := s.d.Box.Open(ch.Config, s.aad(ch.OrgID, ch.Name))
	if err != nil {
		return cfg, fmt.Errorf("open channel settings: %w", err)
	}
	return cfg, json.Unmarshal(plain, &cfg)
}

// Seal seals cfg for the channel name of org (nil for the platform's).
func (s *Service) Seal(org *int64, name string, cfg Config) ([]byte, error) {
	plain, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return s.d.Box.Seal(plain, s.aad(org, name))
}

func (s *Service) aad(org *int64, name string) secrets.AAD {
	if org == nil {
		return s.d.Sealed.AAD(name)
	}
	return s.d.Sealed.AAD(strconv.FormatInt(*org, 10) + "/" + name)
}

func (s *Service) egress(org bool) Egress {
	if org {
		return s.d.Org
	}
	return s.d.Platform
}

var (
	pushoverKey   = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)
	telegramToken = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,64}$`)
	telegramChat  = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{3,31})$`)
	ntfyTopic     = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)
	ntfyToken     = regexp.MustCompile(`^[\x21-\x7e]{1,64}$`)
)

// MaxRecipients is how many addresses an email channel takes.
const MaxRecipients = 20

// Settings checks what a new channel asks for and returns its settings,
// its target (what the channel list shows) and a webhook's generated
// secret. org says the channel is an org's, whose URLs may not be private
// addresses (ADR 0062).
func (s *Service) Settings(req apitypes.CreateAlertChannelRequest, org bool) (cfg Config, target, generated string, err error) {
	guard := s.egress(org).Guard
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

		if err := guard.HostErr(u.Hostname()); err != nil {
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
		if err := guard.HostErr(u.Hostname()); err != nil {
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
		target = PhonesTarget
	case apitypes.ChannelEmail:
		if len(req.To) == 0 {
			return cfg, "", "", invalid("an email channel needs at least one recipient")
		}
		if len(req.To) > MaxRecipients {
			return cfg, "", "", invalid("an email channel takes at most %d recipients; send to a list's address for more", MaxRecipients)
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

// splitNtfyURL splits a topic's URL (https://ntfy.sh/dock, or a server
// under a path) into the server's root, where JSON is published, and the
// topic.
func splitNtfyURL(raw string) (root, topic string, err error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", invalid("an ntfy channel needs the topic's http:// or https:// URL, like https://ntfy.sh/my-alerts")
	}
	dir, topic := "", strings.Trim(u.EscapedPath(), "/")
	if i := strings.LastIndex(topic, "/"); i >= 0 {
		dir, topic = topic[:i], topic[i+1:]
	}
	if !ntfyTopic.MatchString(topic) {
		return "", "", invalid("%q is not an ntfy topic; the URL ends in the topic, like https://ntfy.sh/my-alerts", topic)
	}
	root = u.Scheme + "://" + u.Host + "/"
	if dir != "" {
		root += dir + "/"
	}
	return root, topic, nil
}

func invalid(format string, args ...any) error {
	return datapanel.Errorf(apitypes.CodeValidation, format, args...)
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
