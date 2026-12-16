package channels

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/store"
)

func (s *Service) post(ctx context.Context, ch store.AlertChannel, target string, body []byte, headers map[string]string) error {
	return egress.Post(ctx, s.egress(ch.OrgID != nil).Client, target, body, headers, nil)
}

func (s *Service) postGroup(ctx context.Context, ch store.AlertChannel, cfg Config, group []apitypes.AlertNotification) error {
	switch apitypes.AlertChannelKind(ch.Kind) {
	case apitypes.ChannelDiscord:
		return s.postDiscord(ctx, ch, cfg, group)
	case apitypes.ChannelPushover:
		return s.postPushover(ctx, ch, cfg, group)
	case apitypes.ChannelTelegram:
		return s.postTelegram(ctx, ch, cfg, group)
	case apitypes.ChannelNtfy:
		return s.postNtfy(ctx, ch, cfg, group)
	case apitypes.ChannelPhone:
		return s.d.Host.PostPhones(ctx, ch, group)
	default:
		return s.postSlack(ctx, ch, cfg, group)
	}
}

func (s *Service) postSlack(ctx context.Context, ch store.AlertChannel, cfg Config, group []apitypes.AlertNotification) error {
	texts := make([]string, 0, len(group)+1)
	if len(group) > 1 {
		texts = append(texts, strconv.Itoa(len(group))+" alerts")
	}
	link := s.links(ctx, ch.OrgID)
	for _, n := range group {
		texts = append(texts, slackText(n, link(n.Alert)))
	}
	body, err := json.Marshal(map[string]string{"text": strings.Join(texts, "\n\n")})
	if err != nil {
		return err
	}
	return s.post(ctx, ch, cfg.URL, body, nil)
}

const discordLimit = 2000

type discordMessage struct {
	Content         string `json:"content"`
	AllowedMentions struct {
		Parse []string `json:"parse"`
	} `json:"allowed_mentions"`
}

func (s *Service) postDiscord(ctx context.Context, ch store.AlertChannel, cfg Config, group []apitypes.AlertNotification) error {
	link := s.links(ctx, ch.OrgID)
	texts := make([]string, len(group))
	for i, n := range group {
		texts[i] = discordText(n, link(n.Alert))
	}
	var msg discordMessage
	msg.Content = JoinFitting(texts, "\n\n", discordLimit)
	msg.AllowedMentions.Parse = []string{}
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return s.post(ctx, ch, discordWait(cfg.URL), body, nil)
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

func (s *Service) postPushover(ctx context.Context, ch store.AlertChannel, cfg Config, group []apitypes.AlertNotification) error {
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
	msg.Message = JoinFitting(lines, "\n", pushoverMessageLimit)
	if critical(group) {
		msg.Priority = 1
	}
	if link := s.links(ctx, ch.OrgID)(first.Alert); link != "" {
		msg.URL, msg.URLTitle = link, "Open in Dock"
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return s.post(ctx, ch, s.d.PushoverURL, body, nil)
}

const (
	telegramLimit = 4096
	// ntfyLimit is in runes; ntfy's is 4096 bytes (a longer message turns
	// into an attachment), and a rune takes at most 4.
	ntfyLimit = 1024
	// pushTextLimit bounds one alert's message so that a single alert
	// always fits a Telegram message with its headline, command and link.
	pushTextLimit = 3000
)

type telegramMessage struct {
	ChatID              string `json:"chat_id"`
	Text                string `json:"text"`
	DisableNotification bool   `json:"disable_notification,omitempty"`
	LinkPreview         struct {
		Disabled bool `json:"is_disabled"`
	} `json:"link_preview_options"`
}

// postTelegram sends a group as one plain-text message from the
// channel's bot to its chat: each alert's headline, message, command and
// link. Resolutions and tests arrive silently.
func (s *Service) postTelegram(ctx context.Context, ch store.AlertChannel, cfg Config, group []apitypes.AlertNotification) error {
	link := s.links(ctx, ch.OrgID)
	texts := make([]string, 0, len(group)+1)
	if len(group) > 1 {
		texts = append(texts, strconv.Itoa(len(group))+" alerts")
	}
	for _, n := range group {
		text := clip(headline(n), 300)
		if n.Alert.Message != "" && n.Event != "resolved" {
			text += "\n" + clip(n.Alert.Message, pushTextLimit)
		}
		if n.Alert.Command != "" && n.Event != "resolved" {
			text += "\n" + clip(n.Alert.Command, 300)
		}
		if l := link(n.Alert); l != "" {
			text += "\n" + l
		}
		texts = append(texts, text)
	}
	msg := telegramMessage{ChatID: cfg.Chat, Text: JoinFitting(texts, "\n\n", telegramLimit), DisableNotification: quiet(group)}
	msg.LinkPreview.Disabled = true
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return s.post(ctx, ch, s.d.TelegramURL+"/bot"+cfg.Token+"/sendMessage", body, nil)
}

type ntfyMessage struct {
	Topic    string   `json:"topic"`
	Title    string   `json:"title"`
	Message  string   `json:"message"`
	Priority int      `json:"priority"`
	Tags     []string `json:"tags,omitempty"`
	Click    string   `json:"click,omitempty"`
}

// postNtfy publishes a group as one message to the channel's topic, as
// JSON to the server's root: critical alerts at high priority,
// resolutions low, with an emoji tag for each.
func (s *Service) postNtfy(ctx context.Context, ch store.AlertChannel, cfg Config, group []apitypes.AlertNotification) error {
	root, topic, err := splitNtfyURL(cfg.URL)
	if err != nil {
		return err
	}
	msg := ntfyMessage{Topic: topic, Priority: 3}
	first := group[0]
	var lines []string
	if len(group) == 1 {
		msg.Title = clip(headline(first), 250)
		if first.Alert.Message != "" && first.Event != "resolved" {
			lines = append(lines, clip(first.Alert.Message, pushTextLimit))
		}
		if first.Alert.Command != "" && first.Event != "resolved" {
			lines = append(lines, clip(first.Alert.Command, 300))
		}
		if len(lines) == 0 {
			lines = append(lines, first.Alert.Title)
		}
	} else {
		msg.Title = strconv.Itoa(len(group)) + " alerts"
		for _, n := range group {
			lines = append(lines, clip(headline(n), 300))
		}
		first.Alert = apitypes.Alert{}
	}
	msg.Message = JoinFitting(lines, "\n", ntfyLimit)
	switch {
	case critical(group):
		msg.Priority, msg.Tags = 4, []string{"rotating_light"}
	case quiet(group) && first.Event == "resolved":
		msg.Priority, msg.Tags = 2, []string{"white_check_mark"}
	case !quiet(group):
		msg.Tags = []string{"warning"}
	}
	if link := s.links(ctx, ch.OrgID)(first.Alert); link != "" {
		msg.Click = link
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	var headers map[string]string
	if cfg.Token != "" {
		headers = map[string]string{"Authorization": "Bearer " + cfg.Token}
	}
	return s.post(ctx, ch, root, body, headers)
}

// quiet reports whether a group only says that things are fine: every
// notification in it a resolution or a test.
func quiet(group []apitypes.AlertNotification) bool {
	for _, n := range group {
		if n.Event != "resolved" && n.Event != "test" {
			return false
		}
	}
	return true
}

// critical reports whether a group carries an open critical alert, the
// ones that may wake someone.
func critical(group []apitypes.AlertNotification) bool {
	for _, n := range group {
		if n.Alert.Severity == apitypes.SeverityCritical && n.Event != "resolved" && n.Event != "test" {
			return true
		}
	}
	return false
}

// SignWebhook signs a webhook delivery's body for SignatureHeader with
// the receiver's secret.
func SignWebhook(secret string, at time.Time, body []byte) string {
	t := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(t))
	mac.Write([]byte("."))
	mac.Write(body)
	return "t=" + t + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}
