package core

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

const defaultTelegramURL = "https://api.telegram.org"

const (
	telegramLimit = 4096
	// ntfyLimit is in runes; ntfy's is 4096 bytes (a longer message turns
	// into an attachment), and a rune takes at most 4.
	ntfyLimit = 1024
	// pushTextLimit bounds one alert's message so that a single alert
	// always fits a Telegram message with its headline, command and link.
	pushTextLimit = 3000
)

var (
	telegramToken = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,64}$`)
	telegramChat  = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{3,31})$`)
	ntfyTopic     = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)
	ntfyToken     = regexp.MustCompile(`^[\x21-\x7e]{1,64}$`)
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
func (c *Core) postTelegram(ctx context.Context, ch store.AlertChannel, cfg channelConfig, group []apitypes.AlertNotification) error {
	link := c.alertLinks(ctx, ch.OrgID)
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
	msg := telegramMessage{ChatID: cfg.Chat, Text: joinFitting(texts, "\n\n", telegramLimit), DisableNotification: quiet(group)}
	msg.LinkPreview.Disabled = true
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return c.alerts.post(ctx, ch.OrgID != nil, c.alerts.telegramURL+"/bot"+cfg.Token+"/sendMessage", body, nil)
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
func (c *Core) postNtfy(ctx context.Context, ch store.AlertChannel, cfg channelConfig, group []apitypes.AlertNotification) error {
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
	msg.Message = joinFitting(lines, "\n", ntfyLimit)
	switch {
	case critical(group):
		msg.Priority, msg.Tags = 4, []string{"rotating_light"}
	case quiet(group) && first.Event == "resolved":
		msg.Priority, msg.Tags = 2, []string{"white_check_mark"}
	case !quiet(group):
		msg.Tags = []string{"warning"}
	}
	if link := c.alertLinks(ctx, ch.OrgID)(first.Alert); link != "" {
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
	return c.alerts.post(ctx, ch.OrgID != nil, root, body, headers)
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
