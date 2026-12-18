package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts/channels"
	"github.com/NordTempo/tempoDock/internal/egress"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Phone push (ADR 2026-12-09-phone-push). The app registers the phone
// holding its token in the org it signed in to (RegisterPhone), and an
// org's phone channels push each alert to those phones through Expo's
// push service: a title and one line Dock writes from the alert, never
// its message or command, and only to the people who see the alert. A
// phone whose token no longer works, whose person left the org, or that
// Expo says is gone is dropped. The org's first phone adds a phones
// channel, once: a person's phone gets the org's alerts without setup.

const defaultExpoURL = "https://exp.host/--/api/v2/push/send"

const (
	phonesChannel = "phones"
	// approvalCategory is the app's category with Approve and Deny.
	approvalCategory = "approval"

	expoBatch      = 100
	pushTitleLimit = 100
	pushBodyLimit  = 178
)

var expoPushToken = regexp.MustCompile(`^Expo(nent)?PushToken\[[A-Za-z0-9_-]{1,200}\]$`)

// RegisterPhone registers the phone holding a's token (the app's, signed
// in to an org) for the org's phone channels, replacing what that token
// registered before. The org's first phone adds its phones channel.
func (c *Core) RegisterPhone(ctx context.Context, a Actor, req apitypes.RegisterPhoneRequest) error {
	if err := phoneToken(a); err != nil {
		return err
	}
	if err := a.require(apitypes.ScopeRead, "reading alerts"); err != nil {
		return err
	}
	if !expoPushToken.MatchString(req.PushToken) {
		return invalid("push_token must be an Expo push token, ExponentPushToken[...]")
	}
	if strings.TrimSpace(req.Account) == "" || strings.ContainsFunc(req.Account, isControl) {
		return invalid("account must be the app's name for the account, on one line")
	}
	if err := c.store.SavePhoneDevice(ctx, store.SavePhoneDeviceParams{
		OrgID: a.OrgID, TokenID: a.TokenID, PushToken: req.PushToken, Account: req.Account, CreatedAt: now(),
	}); err != nil {
		return err
	}
	c.addPhonesChannel(ctx, a.OrgID)
	return nil
}

// UnregisterPhone stops pushes to the phone holding a's token in its org.
func (c *Core) UnregisterPhone(ctx context.Context, a Actor) error {
	if err := phoneToken(a); err != nil {
		return err
	}
	return c.store.DeletePhoneDevice(ctx, store.DeletePhoneDeviceParams{TokenID: a.TokenID, OrgID: a.OrgID})
}

func phoneToken(a Actor) error {
	if a.Kind != "token" || a.UserID == 0 || a.OrgID == 0 {
		return invalid("a phone registers with the token the app signed in with, in an organization")
	}
	return nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

// addPhonesChannel adds the org's phones channel unless it was added
// before or the org has a phone channel; it is marked added only once
// one exists, so a name taken by another channel is tried again with the
// next phone.
func (c *Core) addPhonesChannel(ctx context.Context, org int64) {
	o, err := c.store.GetOrg(ctx, org)
	if err != nil || o.PhonesChannelAdded {
		return
	}
	channels, err := c.store.ListAlertChannels(ctx, org)
	if err != nil {
		c.log.Error("phones: list channels", "org", org, "err", err)
		return
	}
	if !slices.ContainsFunc(channels, func(ch store.AlertChannel) bool {
		return apitypes.AlertChannelKind(ch.Kind) == apitypes.ChannelPhone
	}) {
		never := 0
		if _, err := c.CreateAlertChannel(ctx, System.InOrg(org), false, apitypes.CreateAlertChannelRequest{
			Name: phonesChannel, Kind: apitypes.ChannelPhone, MinSeverity: apitypes.SeverityWarning, RenotifyMinutes: &never,
		}); err != nil {
			c.log.Warn("phones: add the phones channel", "org", org, "err", err)
			return
		}
	}
	if _, err := c.store.ClaimPhonesChannel(ctx, org); err != nil {
		c.log.Error("phones: mark the phones channel added", "org", org, "err", err)
	}
}

type expoMessage struct {
	To       string   `json:"to"`
	Title    string   `json:"title"`
	Body     string   `json:"body"`
	Data     pushData `json:"data"`
	Sound    string   `json:"sound,omitempty"`
	Priority string   `json:"priority"`
	// CategoryID names the app's notification category, whose buttons
	// show on the push: approvalCategory on an access request.
	CategoryID string `json:"categoryId,omitempty"`
}

// pushData is what a tap needs: the app's account, and the alert to open
// (none for a group, which opens the Inbox), or for an error alert the
// error issue, whose page the app opens.
type pushData struct {
	Account string `json:"account"`
	Alert   int64  `json:"alert,omitempty"`
	Error   int64  `json:"error,omitempty"`
}

type expoTicket struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Details struct {
		Error string `json:"error"`
	} `json:"details"`
}

func (c *Core) postPhones(ctx context.Context, ch store.AlertChannel, group []apitypes.AlertNotification) error {
	if ch.OrgID == nil {
		return nil
	}
	org, err := c.store.GetOrg(ctx, *ch.OrgID)
	if err != nil {
		return err
	}
	devices, err := c.store.ListPhoneDevices(ctx, org.ID)
	if err != nil {
		return err
	}
	rows := map[int64]store.Alert{}
	for _, n := range group {
		if n.Alert.ID == 0 {
			continue
		}
		if r, err := c.store.GetAlert(ctx, n.Alert.ID); err == nil {
			rows[r.ID] = r
		} else if !store.IsNotFound(err) {
			return err
		}
	}
	var msgs []expoMessage
	var to []store.PhoneDevice
	pushed := map[string]bool{}
	for _, d := range devices {
		if pushed[d.PushToken] {
			continue
		}
		a, ok := c.phoneOwner(ctx, d, org.Slug)
		if !ok {
			continue
		}
		var theirs []apitypes.AlertNotification
		for _, n := range group {
			if r, known := rows[n.Alert.ID]; n.Alert.ID == 0 || known && a.seesAlert(r) {
				theirs = append(theirs, n)
			}
		}
		if len(theirs) == 0 {
			continue
		}
		pushed[d.PushToken] = true
		msgs = append(msgs, phonePush(d, theirs))
		to = append(to, d)
	}
	if len(msgs) == 0 && slices.ContainsFunc(group, func(n apitypes.AlertNotification) bool { return n.Event == "test" }) {
		return errors.New("no phone gets this channel's pushes: nobody in the organization is signed in with Dock's app and allows notifications")
	}
	sent, failed := 0, error(nil)
	for start := 0; start < len(msgs); start += expoBatch {
		end := min(start+expoBatch, len(msgs))
		n, err := c.pushExpo(ctx, msgs[start:end], to[start:end])
		if de, ok := errors.AsType[*egress.Error](err); ok && de.Final() && end-start > 1 {
			// Expo refuses a whole request for one bad phone (one from
			// another Expo project): send each on its own.
			for i := start; i < end; i++ {
				one, err := c.pushExpo(ctx, msgs[i:i+1], to[i:i+1])
				sent += one
				if err != nil {
					failed = err
					c.log.Warn("phones: a push was refused", "phone", to[i].ID, "err", err)
				}
			}
			continue
		}
		sent += n
		if err != nil {
			failed = err
		}
	}
	if sent == 0 {
		return failed
	}
	return nil
}

// phoneOwner is the person a phone is registered for, as they are now in
// the org; ok is false when the phone gets nothing. A phone whose token
// no longer works, or whose person left the org, is dropped.
func (c *Core) phoneOwner(ctx context.Context, d store.PhoneDevice, slug string) (Actor, bool) {
	row, err := c.store.GetTokenByIDWithOwner(ctx, d.TokenID)
	if err == nil {
		var a Actor
		if a, err = c.tokenActor(ctx, row, slug); err == nil {
			_, err = alertsIn(a, false, apitypes.ScopeRead, "reading alerts")
			return a, err == nil && a.OrgID == d.OrgID
		}
	}
	if code := CodeOf(err); store.IsNotFound(err) || code == apitypes.CodeUnauthorized || code == apitypes.CodeNotFound {
		c.dropPhone(ctx, d.ID)
	} else {
		c.log.Warn("phones: check a phone's owner", "phone", d.ID, "err", err)
	}
	return Actor{}, false
}

func (c *Core) dropPhone(ctx context.Context, id int64) {
	if err := c.store.DeletePhoneDeviceByID(ctx, id); err != nil {
		c.log.Error("phones: drop a phone", "phone", id, "err", err)
	}
}

// pushExpo sends one batch and says how many pushes Expo took. A phone
// Expo says is gone is dropped; postPhones fails only when no push went
// through, so a retry repeats none.
func (c *Core) pushExpo(ctx context.Context, msgs []expoMessage, to []store.PhoneDevice) (int, error) {
	body, err := json.Marshal(msgs)
	if err != nil {
		return 0, err
	}
	var answer struct {
		Data []expoTicket `json:"data"`
	}
	if err := egress.Post(ctx, c.alerts.orgClient, c.alerts.expoURL, body, map[string]string{"Accept": "application/json"}, &answer); err != nil {
		return 0, err
	}
	ok, refused := 0, ""
	for i, t := range answer.Data {
		switch {
		case i >= len(to):
		case t.Status == "ok":
			ok++
		case t.Details.Error == "DeviceNotRegistered":
			c.dropPhone(ctx, to[i].ID)
		case refused == "":
			refused = strings.TrimSpace(t.Details.Error + " " + t.Message)
		}
	}
	if refused != "" {
		return ok, fmt.Errorf("expo refused a push: %s", clip(refused, 300))
	}
	return ok, nil
}

func phonePush(d store.PhoneDevice, group []apitypes.AlertNotification) expoMessage {
	m := expoMessage{To: d.PushToken, Data: pushData{Account: d.Account}, Priority: "default"}
	titles := make([]string, len(group))
	for i, n := range group {
		titles[i], m.Body = phoneText(n)
		if n.Event != "resolved" {
			m.Sound = "default"
			if n.Event != "test" && n.Alert.Severity == apitypes.SeverityCritical {
				m.Priority = "high"
			}
		}
	}
	if len(group) == 1 {
		n := group[0]
		m.Title, m.Data.Alert = titles[0], n.Alert.ID
		if n.Alert.Target != nil {
			m.Data.Error = n.Alert.Target.ErrorIssue
		}
		if n.Alert.Kind == apitypes.AlertAccessRequest && n.Event != "resolved" {
			m.CategoryID = approvalCategory
		}
		return m
	}
	m.Title = strconv.Itoa(len(group)) + " alerts"
	m.Body = channels.JoinFitting(titles, "; ", pushBodyLimit)
	return m
}

// phoneText is a push's title and one line for n: the alert's title
// (without the error text an error alert quotes) and where it is. Neither
// carries the alert's message or command, which can quote logs.
func phoneText(n apitypes.AlertNotification) (title, line string) {
	a := n.Alert
	title = a.Title
	if a.Kind == apitypes.AlertNewError || a.Kind == apitypes.AlertErrorRegressed || a.Kind == apitypes.AlertErrorSpike {
		title, _, _ = strings.Cut(title, ": ")
	}
	switch n.Event {
	case "resolved":
		title = "Resolved: " + title
	case "reminder":
		title = "Still open: " + title
	case "repeated":
		title = "Again: " + title
	}
	var where []string
	for _, part := range []string{a.Project, a.Environment, a.Service} {
		if part != "" {
			where = append(where, part)
		}
	}
	if len(where) == 0 && a.Server != "" {
		where = append(where, a.Server)
	}
	if a.Count > 1 {
		where = append(where, strconv.FormatInt(a.Count, 10)+" times")
	}
	line = strings.Join(where, " · ")
	switch {
	case n.Event == "test":
		line = a.Message
	case line == "" && a.Severity == apitypes.SeverityCritical:
		line = "Critical"
	case line == "":
		line = "Warning"
	}
	return clip(oneLine(title), pushTitleLimit-1), clip(oneLine(line), pushBodyLimit-1)
}
