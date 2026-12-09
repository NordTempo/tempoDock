package core

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// phoneLogin signs who in through the browser approval, as the phone app
// does, and returns the token's actor.
func (h *requestHarness) phoneLogin(who Actor, approver bool) Actor {
	h.t.Helper()
	s, err := h.c.StartCLILogin(h.ctx, apitypes.CLILoginStartRequest{ClientName: "Dock for iPhone", Hostname: "phone", OS: "ios/19", Approver: approver}, "198.51.100.7")
	if err != nil {
		h.t.Fatal(err)
	}
	if l, err := h.c.CLILogin(h.ctx, who, s.UserCode, "198.51.100.7"); err != nil || l.Approver != approver {
		h.t.Fatalf("approval page: %+v %v", l, err)
	}
	if err := h.c.DecideCLILogin(h.ctx, who, s.UserCode, "198.51.100.7", true); err != nil {
		h.t.Fatal(err)
	}
	got, err := h.c.WaitCLILogin(h.ctx, s.DeviceCode)
	if err != nil {
		h.t.Fatal(err)
	}
	a, err := h.c.AuthenticateToken(h.ctx, got.Token, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

// TestPhoneApproves: a login that asked to approve, and was approved as
// such, decides access requests; a plain `dock login` doesn't, and no
// token decides one it asked itself.
func TestPhoneApproves(t *testing.T) {
	h := newRequestHarness(t)
	ada := h.cliUser("ada@example.com", apitypes.ScopeAdmin)
	laptop := h.phoneLogin(ada, false)
	phone := h.phoneLogin(ada, true)

	first := h.ask("1", "").Request
	if got, err := h.c.GetRequest(h.ctx, laptop, first); err != nil || got.Decide {
		t.Fatalf("plain login's view: %+v %v", got, err)
	}
	for _, approve := range []bool{true, false} {
		if _, err := h.c.DecideRequest(h.ctx, laptop, first, approve, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeForbidden {
			t.Fatalf("plain login decides (approve %v): %v", approve, err)
		}
	}
	if _, err := h.c.CheckRequest(h.ctx, laptop, first); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("plain login checks: %v", err)
	}

	if got, err := h.c.GetRequest(h.ctx, phone, first); err != nil || !got.Decide || got.Args == nil {
		t.Fatalf("phone's view: %+v %v", got, err)
	}
	if c, err := h.c.CheckRequest(h.ctx, phone, first); err != nil || !c.OK {
		t.Fatalf("phone checks: %+v %v", c, err)
	}
	done, err := h.c.DecideRequest(h.ctx, phone, first, true, apitypes.DecideAccessRequest{})
	if err != nil || done.Status != apitypes.RequestDone || done.DecidedBy != "ada@example.com" || !h.staged() {
		t.Fatalf("phone approves: %+v %v", done, err)
	}
	if rejected, err := h.c.DecideRequest(h.ctx, phone, h.ask("2", "").Request, false, apitypes.DecideAccessRequest{}); err != nil || rejected.Status != apitypes.RequestRejected {
		t.Fatalf("phone rejects: %+v %v", rejected, err)
	}

	// The lock holds the phone like any token; what it asks, someone else decides.
	req := apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"A": "3"}}
	_, err = h.c.SetVariables(h.ctx, phone, EnvRef{"shop", "production"}, req)
	args, _ := json.Marshal(req)
	le, ok := errors.AsType[*LockedError](h.c.FileRequest(h.ctx, phone, err, Call{Via: "test", Op: "set-variables", Title: "Set variables", Args: args}))
	if !ok || le.Request == 0 {
		t.Fatalf("phone in a locked environment: %v", err)
	}
	if got, err := h.c.GetRequest(h.ctx, phone, le.Request); err != nil || got.Decide {
		t.Fatalf("phone's view of its own request: %+v %v", got, err)
	}
	if _, err := h.c.DecideRequest(h.ctx, phone, le.Request, true, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("phone approves its own request: %v", err)
	}
	// It sees the values its person may reveal, which the app shows after Face ID.
	_, locked := h.c.SetVariables(h.ctx, h.agent, EnvRef{"shop", "production"}, apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"B": "x"}})
	mcp, ok := errors.AsType[*LockedError](h.c.FileRequest(h.ctx, h.agent, locked, Call{Via: "mcp", Op: "set_variables", Args: []byte(`{"project":"shop","environment":"production","service":"web","set":{"B":"secret"}}`)}))
	if !ok {
		t.Fatalf("no request filed: %v", locked)
	}
	if got, err := h.c.GetRequest(h.ctx, phone, mcp.Request); err != nil || len(got.Changes) != 1 || got.Changes[0].New == nil || *got.Changes[0].New != "secret" {
		t.Fatalf("phone's preview: %+v %v", got.Changes, err)
	}
	if _, err := h.c.StartCLILogin(h.ctx, apitypes.CLILoginStartRequest{ClientName: "x", Platform: true, Approver: true}, "198.51.100.8"); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("platform approver login: %v", err)
	}
}
