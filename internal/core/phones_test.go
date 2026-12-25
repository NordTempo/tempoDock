package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
)

// fakeExpo answers like Expo's push API: ok for each message, except
// DeviceNotRegistered for a token naming "gone", and refuses a whole
// request holding a token naming "other" (another Expo project's). It
// keeps what it took.
func fakeExpo(t *testing.T) (url string, got func() []expoMessage) {
	var mu sync.Mutex
	var msgs []expoMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch []expoMessage
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if slices.ContainsFunc(batch, func(m expoMessage) bool { return strings.Contains(m.To, "other") }) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": "PUSH_TOO_MANY_EXPERIENCE_IDS"}}})
			return
		}
		mu.Lock()
		msgs = append(msgs, batch...)
		mu.Unlock()
		tickets := make([]map[string]any, len(batch))
		for i, m := range batch {
			tickets[i] = map[string]any{"status": "ok", "id": "t"}
			if strings.Contains(m.To, "gone") {
				tickets[i] = map[string]any{"status": "error", "message": "not registered", "details": map[string]string{"error": "DeviceNotRegistered"}}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": tickets})
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []expoMessage {
		mu.Lock()
		defer mu.Unlock()
		return append([]expoMessage(nil), msgs...)
	}
}

// The org's first phone adds a phones channel, which pushes each alert's
// title and one line, never its message or command, to the phones whose
// person still signs in, and drops the phones that can't get it.
func TestPhonePush(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.c.AllowLoopbackAlertChannels(true)
	url, got := fakeExpo(t)
	h.c.alerts.expoURL = url

	ada := h.phoneLogin(h.cliUser("ada@example.com", apitypes.ScopeDeploy), false)
	bob := h.phoneLogin(h.cliUser("bob@example.com", apitypes.ScopeRead), false)
	cy := h.phoneLogin(h.cliUser("cy@example.com", apitypes.ScopeRead), false)
	for _, p := range []struct {
		who  Actor
		push string
	}{{ada, "ExponentPushToken[ada]"}, {bob, "ExponentPushToken[bob]"}, {cy, "ExponentPushToken[gone]"}} {
		if err := h.c.RegisterPhone(h.ctx, p.who, apitypes.RegisterPhoneRequest{PushToken: p.push, Account: "dock.example.com~" + p.who.Email}); err != nil {
			t.Fatal(err)
		}
	}
	channels, err := h.c.ListAlertChannels(h.ctx, testSystem, false)
	if err != nil || len(channels) != 1 || channels[0].Name != "phones" || channels[0].Kind != apitypes.ChannelPhone || channels[0].RenotifyMinutes != 0 {
		t.Fatalf("channels after the first phones = %+v, %v", channels, err)
	}
	if err := h.c.RevokeOwnToken(h.ctx, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetAlertChannel(h.ctx, testSystem, false, "phones", apitypes.SetAlertChannelRequest{Errors: new(true)}); err != nil {
		t.Fatal(err)
	}

	h.c.alerting.Signal(h.ctx, alerts.Signal{
		Key: "e", Kind: apitypes.AlertNewError, Severity: apitypes.SeverityCritical,
		Title: "New error in shop/production/web: password hunter2 rejected", Message: "First seen in release 3.",
		Command: "dock errors show 1", Project: "shop", Environment: "production", Service: "web", OrgID: 1,
	})
	h.outboxSent()
	msgs := got()
	if len(msgs) != 2 || msgs[0].To != "ExponentPushToken[ada]" || msgs[1].To != "ExponentPushToken[gone]" {
		t.Fatalf("pushed %+v, want ada's and cy's phones", msgs)
	}
	alert := h.openAlert("e", true)
	want := expoMessage{
		To: "ExponentPushToken[ada]", Title: "New error in shop/production/web", Body: "shop · production · web",
		Data: pushData{Account: "dock.example.com~ada@example.com", Alert: alert.ID}, Sound: "default", Priority: "high",
	}
	if msgs[0] != want {
		t.Fatalf("push = %+v, want %+v", msgs[0], want)
	}
	devices, err := h.store.ListPhoneDevices(h.ctx, 1)
	if err != nil || len(devices) != 1 || devices[0].TokenID != ada.TokenID {
		t.Fatalf("phones left = %+v, %v; want only ada's (bob's token revoked, cy's phone gone)", devices, err)
	}

	if err := h.c.RemoveAlertChannel(h.ctx, testSystem, false, "phones"); err != nil {
		t.Fatal(err)
	}
	if err := h.c.RegisterPhone(h.ctx, cy, apitypes.RegisterPhoneRequest{PushToken: "ExponentPushToken[cy]", Account: "cy"}); err != nil {
		t.Fatal(err)
	}
	if channels, _ := h.c.ListAlertChannels(h.ctx, testSystem, false); len(channels) != 0 {
		t.Fatalf("a removed phones channel came back: %+v", channels)
	}
	if err := h.c.RegisterPhone(h.ctx, cy, apitypes.RegisterPhoneRequest{PushToken: "https://evil.example", Account: "cy"}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("a push token that isn't Expo's: %v", err)
	}
	if _, err := h.c.CreateAlertChannel(h.ctx, testSystem, true, apitypes.CreateAlertChannelRequest{Name: "p", Kind: apitypes.ChannelPhone}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("a platform phone channel: %v", err)
	}
}

// A group of alerts is one push that opens the Inbox; resolutions are
// silent; an open access request carries Approve and Deny; an error
// alert's push opens its issue.
func TestPhonePushText(t *testing.T) {
	t.Parallel()
	d := store.PhoneDevice{PushToken: "ExponentPushToken[x]", Account: "acct"}
	down := apitypes.Alert{ID: 4, Kind: apitypes.AlertUptimeDown, Severity: apitypes.SeverityWarning, Title: "web is down", Server: "vps-1", Count: 3}
	disk := apitypes.Alert{ID: 5, Kind: apitypes.AlertDisk, Severity: apitypes.SeverityCritical, Title: "Disk 91% full on vps-1"}
	one := phonePush(d, []apitypes.AlertNotification{{Event: "resolved", Alert: down}})
	if one.Title != "Resolved: web is down" || one.Body != "vps-1 · 3 times" || one.Sound != "" || one.Data.Alert != 4 {
		t.Fatalf("resolved push = %+v", one)
	}
	group := phonePush(d, []apitypes.AlertNotification{{Event: "opened", Alert: down}, {Event: "opened", Alert: disk}})
	ask := apitypes.Alert{ID: 6, Kind: apitypes.AlertAccessRequest, Severity: apitypes.SeverityWarning, Title: "Agent asks to set 2 variables", Project: "shop", Environment: "production"}
	if p := phonePush(d, []apitypes.AlertNotification{{Event: "opened", Alert: ask}}); p.CategoryID != approvalCategory || p.Data.Alert != 6 {
		t.Fatalf("access request push = %+v, want Approve and Deny on it", p)
	}
	if p := phonePush(d, []apitypes.AlertNotification{{Event: "resolved", Alert: ask}}); p.CategoryID != "" {
		t.Fatalf("a decided request's push has buttons: %+v", p)
	}
	if group.Title != "2 alerts" || group.Body != "web is down; Disk 91% full on vps-1" || group.Data.Alert != 0 || group.Priority != "high" {
		t.Fatalf("group push = %+v", group)
	}
	spike := apitypes.Alert{ID: 7, Kind: apitypes.AlertErrorSpike, Title: "Error spiking in shop/production/web: TypeError: x", Target: &apitypes.AlertTarget{ErrorIssue: 12}}
	if p := phonePush(d, []apitypes.AlertNotification{{Event: "opened", Alert: spike}}); p.Data.Error != 12 || p.Title != "Error spiking in shop/production/web" {
		t.Fatalf("error push = %+v, want its issue to open and no error text", p)
	}
}

// A phone from another Expo project, which makes Expo refuse a whole
// request, doesn't keep the others' pushes from going out; a phones
// channel whose name was taken is added with a later phone; testing a
// phone channel no phone gets fails.
func TestPhonePushAroundTrouble(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.c.AllowLoopbackAlertChannels(true)
	url, got := fakeExpo(t)
	h.c.alerts.expoURL = url
	h.channel(apitypes.CreateAlertChannelRequest{Name: "phones", Kind: apitypes.ChannelSlack, URL: url + "/slack"})

	ada := h.phoneLogin(h.cliUser("ada@example.com", apitypes.ScopeDeploy), false)
	if err := h.c.RegisterPhone(h.ctx, ada, apitypes.RegisterPhoneRequest{PushToken: "ExponentPushToken[ada]", Account: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := h.c.RemoveAlertChannel(h.ctx, testSystem, false, "phones"); err != nil {
		t.Fatal(err)
	}
	test, err := h.c.TestAlertChannel(h.ctx, testSystem, false, "phones")
	if CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("a phones channel while its name was taken: %+v, %v", test, err)
	}
	dee := h.phoneLogin(h.cliUser("dee@example.com", apitypes.ScopeRead), false)
	if err := h.c.RegisterPhone(h.ctx, dee, apitypes.RegisterPhoneRequest{PushToken: "ExponentPushToken[other]", Account: "d"}); err != nil {
		t.Fatal(err)
	}
	if test, err = h.c.TestAlertChannel(h.ctx, testSystem, false, "phones"); err != nil || !test.OK {
		t.Fatalf("test with ada's phone among them = %+v, %v", test, err)
	}
	if msgs := got(); len(msgs) != 1 || msgs[0].To != "ExponentPushToken[ada]" {
		t.Fatalf("pushed %+v, want ada's phone alone", msgs)
	}

	if err := h.c.UnregisterPhone(h.ctx, ada); err != nil {
		t.Fatal(err)
	}
	if err := h.c.UnregisterPhone(h.ctx, dee); err != nil {
		t.Fatal(err)
	}
	if test, err = h.c.TestAlertChannel(h.ctx, testSystem, false, "phones"); err != nil || test.OK {
		t.Fatalf("test with no phones = %+v, %v; want it to fail", test, err)
	}
}
