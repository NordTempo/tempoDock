package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// requestHarness is a locked shop/production with a web service, an
// agent token and a replayer that runs SetVariables like the API would.
type requestHarness struct {
	*harness
	agent, admin Actor
}

func newRequestHarness(t *testing.T) *requestHarness {
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.lock("production")
	rh := &requestHarness{harness: h,
		agent: h.token(testSystem, apitypes.CreateTokenRequest{Name: "claude", Scope: apitypes.ScopeDeploy}),
		admin: Actor{Kind: "user", OrgID: 1, Name: "saile@example.com", UserID: 1, Scope: apitypes.ScopeAdmin},
	}
	h.c.SetReplayer("test", func(ctx context.Context, a Actor, op string, args json.RawMessage) (json.RawMessage, error) {
		if op == "restart" {
			rel, err := h.c.Restart(ctx, a, ServiceRef{"shop", "production", "web"})
			if err != nil {
				return nil, err
			}
			return json.Marshal(rel)
		}
		var req apitypes.SetVariablesRequest
		if err := json.Unmarshal(args, &req); err != nil {
			return nil, err
		}
		res, err := h.c.SetVariables(ctx, a, EnvRef{"shop", "production"}, req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	})
	return rh
}

// ask tries to set A=value as the agent and files the refusal.
func (h *requestHarness) ask(value, reason string) *LockedError {
	h.t.Helper()
	req := apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"A": value}}
	_, err := h.c.SetVariables(h.ctx, h.agent, EnvRef{"shop", "production"}, req)
	args, _ := json.Marshal(req)
	err = h.c.FileRequest(h.ctx, h.agent, err, Call{Via: "test", Op: "set-variables", Title: "Set variables", Args: args, Reason: reason})
	le, ok := errors.AsType[*LockedError](err)
	if !ok || le.Request == 0 || CodeOf(err) != apitypes.CodeEnvironmentLocked {
		h.t.Fatalf("want a filed request, got %v", err)
	}
	return le
}

// askIn files the agent's refused shared variable in env as a request.
func (h *requestHarness) askIn(env string) int64 {
	h.t.Helper()
	req := apitypes.SetVariablesRequest{Set: map[string]string{"B": "1"}}
	_, err := h.c.SetVariables(h.ctx, h.agent, EnvRef{"shop", env}, req)
	args, _ := json.Marshal(req)
	err = h.c.FileRequest(h.ctx, h.agent, err, Call{Via: "test", Op: "set-variables", Title: "Set variables", Args: args})
	le, ok := errors.AsType[*LockedError](err)
	if !ok || le.Request == 0 {
		h.t.Fatalf("want a filed request in %s, got %v", env, err)
	}
	return le.Request
}

// staged reports whether A is staged on web.
func (h *requestHarness) staged() bool {
	h.t.Helper()
	ch, err := h.c.GetChanges(h.ctx, testSystem, EnvRef{"shop", "production"}, true)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, v := range ch.Variables {
		if v.Key == "A" {
			return true
		}
	}
	return false
}

// TestRequestApproveRuns: a refused change becomes one request (an
// identical retry joins it and adds its reason); approving it runs it as
// the agent, audited with both names.
func TestRequestApproveRuns(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	first := h.ask("1", "")
	again := h.ask("1", "launch prices")
	if again.Request != first.Request || !strings.Contains(again.Error(), "dock request wait") {
		t.Fatalf("retry filed #%d, first #%d: %v", again.Request, first.Request, again)
	}
	got, err := h.c.GetRequest(h.ctx, h.admin, first.Request)
	if err != nil || got.Status != apitypes.RequestPending || got.Reason != "launch prices" || !strings.Contains(string(got.Args), `"A":"1"`) ||
		got.Summary != "token claude: setting variables in shop/production" {
		t.Fatalf("request: %+v %v", got, err)
	}
	// The agent sees its own, without the arguments.
	if mine, err := h.c.GetRequest(h.ctx, h.agent, first.Request); err != nil || mine.Args != nil {
		t.Fatalf("agent's view: %+v %v", mine, err)
	}
	// Tokens never decide, not even an admin's.
	if _, err := h.c.DecideRequest(h.ctx, h.agent, first.Request, true, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("token approves: %v", err)
	}
	done, err := h.c.DecideRequest(h.ctx, h.admin, first.Request, true, apitypes.DecideAccessRequest{Comment: "go"})
	if err != nil || done.Status != apitypes.RequestDone || done.DecidedBy != "saile@example.com" || len(done.Result) == 0 {
		t.Fatalf("approve: %+v %v", done, err)
	}
	if !h.staged() {
		t.Fatal("A isn't staged after approval")
	}
	evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "variables.set"})
	if err != nil || len(evs) == 0 || evs[0].Actor != "claude" || !strings.Contains(evs[0].Summary, "approved by saile@example.com") {
		t.Fatalf("audit: %+v %v", evs, err)
	}
	if _, err := h.c.DecideRequest(h.ctx, h.admin, first.Request, false, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("deciding twice: %v", err)
	}
	// The grant was for that call alone: the next change is a new request.
	if next := h.ask("2", ""); next.Request == first.Request {
		t.Fatal("the approval outlived its call")
	}
}

// TestRequestRejectAndExpire: a rejected request runs nothing; one past
// its time is expired, can't be approved, and a retry files a new one.
func TestRequestRejectAndExpire(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	r := h.ask("1", "")
	out, err := h.c.DecideRequest(h.ctx, h.admin, r.Request, false, apitypes.DecideAccessRequest{Comment: "not now"})
	if err != nil || out.Status != apitypes.RequestRejected || out.Comment != "not now" || h.staged() {
		t.Fatalf("reject: %+v %v", out, err)
	}

	r = h.ask("2", "")
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE access_requests SET expires_at = ? WHERE id = ?", now().Add(-time.Minute), r.Request); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.c.GetRequest(h.ctx, h.admin, r.Request); got.Status != apitypes.RequestExpired {
		t.Fatalf("past its time: %s", got.Status)
	}
	if _, err := h.c.DecideRequest(h.ctx, h.admin, r.Request, true, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("approve expired: %v", err)
	}
	if again := h.ask("2", ""); again.Request == r.Request {
		t.Fatal("a retry joined the expired request")
	}
	if err := h.c.expireRequests(h.ctx, now()); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.store.GetAccessRequest(h.ctx, r.Request); got.Status != string(apitypes.RequestExpired) {
		t.Fatalf("stored: %s", got.Status)
	}
}

// TestRequestRevalidates: approval runs the call as things are now: a
// call that no longer applies fails with its own error, and the request
// says so.
func TestRequestRevalidates(t *testing.T) {
	t.Parallel()
	// A deploy started meanwhile: restarting no longer applies.
	h2 := newRequestHarness(t)
	web := ServiceRef{"shop", "production", "web"}
	h2.deploy(web, "app:1")
	_, err := h2.c.Restart(h2.ctx, h2.agent, web)
	err = h2.c.FileRequest(h2.ctx, h2.agent, err, Call{Via: "test", Op: "restart", Title: "Restart", Args: json.RawMessage(`{}`)})
	le, _ := errors.AsType[*LockedError](err)
	if le == nil || le.Request == 0 {
		t.Fatalf("restart: %v", err)
	}
	r := le
	defer h2.rt.HoldHealthChecks()()
	if _, err := h2.c.DeployImage(h2.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:2"}); err != nil {
		t.Fatal(err)
	}
	out, err := h2.c.DecideRequest(h2.ctx, h2.admin, r.Request, true, apitypes.DecideAccessRequest{})
	if err != nil || out.Status != apitypes.RequestFailed || !strings.Contains(out.Error, "already deploying") {
		t.Fatalf("no longer applies: %+v %v", out, err)
	}
	if got, _ := h2.c.GetRequest(h2.ctx, h2.admin, r.Request); got.ChangesSince == nil || *got.ChangesSince == 0 {
		t.Fatalf("changes since: %+v", got.ChangesSince)
	}
}

// TestRequestInterruptedByRestart: a run a restart cut off fails.
func TestRequestInterruptedByRestart(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	r := h.ask("1", "")
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE access_requests SET status = 'approved' WHERE id = ?", r.Request); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if got, _ := h.c.GetRequest(h.ctx, h.admin, r.Request); got.Status != apitypes.RequestFailed || !strings.Contains(got.Error, "restarted") {
		t.Fatalf("after restart: %+v", got)
	}
}

// TestAskFirst: an actor that asks first files a request for a change in
// an unlocked environment, and can't change anything outside one.
func TestAskFirst(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.CreateServiceRequest{Name: "web", Image: "app:1"}); err != nil {
		t.Fatal(err)
	}
	_, err := h.c.SetVariables(h.ctx, h.agent.AskFirst(), EnvRef{"shop", "staging"}, apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"A": "1"}})
	if CodeOf(err) != apitypes.CodeEnvironmentLocked {
		t.Fatalf("ask first in staging: %v", err)
	}
	if _, err := h.c.CreateEnvironment(h.ctx, h.agent.AskFirst(), "shop", apitypes.CreateEnvironmentRequest{Name: "qa"}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("ask first outside an environment: %v", err)
	}
}

// waitFor waits in the background, as the admin, for request id to be
// decided, and returns where its answer arrives once the waiter has
// subscribed, so what decides it next wakes it.
func (h *requestHarness) waitFor(id int64) <-chan apitypes.AccessRequest {
	got := make(chan apitypes.AccessRequest, 1)
	before := h.c.bus.subscriptions()
	go func() {
		r, err := h.c.WaitRequest(h.ctx, h.admin, id, 5*time.Second)
		if err != nil {
			h.t.Errorf("wait: %v", err)
		}
		got <- r
	}()
	eventually(h.t, "the waiter to subscribe", func() bool { return h.c.bus.subscriptions() > before })
	return got
}

// TestRequestEndsWhenTokenRevoked: revoking the token that asked rejects
// its pending requests at once, for the system: waiters hear of it, the
// alert resolves, and there is nothing left to approve.
func TestRequestEndsWhenTokenRevoked(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	r := h.ask("1", "")
	h.openAlert(requestAlertKey(r.Request), true)
	waiter := h.waitFor(r.Request)
	if err := h.c.RevokeToken(h.ctx, testSystem, h.agent.TokenID); err != nil {
		t.Fatal(err)
	}
	got := <-waiter
	if got.Status != apitypes.RequestRejected || got.DecidedBy != "system" || !strings.Contains(got.Comment, "revoked") {
		t.Fatalf("after revoke: %+v", got)
	}
	h.openAlert(requestAlertKey(r.Request), false)
	if _, err := h.c.DecideRequest(h.ctx, h.admin, r.Request, true, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeConflict || h.staged() {
		t.Fatalf("approve after revoke: %v", err)
	}
}

// TestRequestEndsWhenProjectArchived: archiving the project rejects its
// pending requests.
func TestRequestEndsWhenProjectArchived(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	r := h.ask("1", "")
	if _, err := h.c.ArchiveProject(h.ctx, testSystem, "shop"); err != nil {
		t.Fatal(err)
	}
	got, err := h.c.GetRequest(h.ctx, h.admin, r.Request)
	if err != nil || got.Status != apitypes.RequestRejected || got.Comment != "its project was archived" {
		t.Fatalf("after archive: %+v %v", got, err)
	}
	h.openAlert(requestAlertKey(r.Request), false)
}

// TestRequestExpiryWakesWaiter: a waiter wakes when the request's time
// runs out and sees it expired; the retention pass resolves its alert.
func TestRequestExpiryWakesWaiter(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	r := h.ask("1", "")
	h.openAlert(requestAlertKey(r.Request), true)
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE access_requests SET expires_at = ? WHERE id = ?", now().Add(100*time.Millisecond), r.Request); err != nil {
		t.Fatal(err)
	}
	// No waitFor barrier: the request may run out before the waiter is
	// seen subscribed, and a waiter that reads it expired returns at once.
	if got, err := h.c.WaitRequest(h.ctx, h.admin, r.Request, 5*time.Second); err != nil || got.Status != apitypes.RequestExpired {
		t.Fatalf("waiter got %s %v", got.Status, err)
	}
	if err := h.c.expireRequests(h.ctx, now()); err != nil {
		t.Fatal(err)
	}
	h.openAlert(requestAlertKey(r.Request), false)
}

// TestRequestEndsWhenUnlocked: unlocking an environment, or opening it
// for a while, expires its pending requests at once: waiters hear why,
// the alerts resolve, nothing is left to approve, and the token's call
// goes through when made again. Other environments' requests stay.
func TestRequestEndsWhenUnlocked(t *testing.T) {
	t.Parallel()
	for _, minutes := range []int{0, 30} {
		h := newRequestHarness(t)
		if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
			t.Fatal(err)
		}
		h.lock("staging")
		other := h.askIn("staging")
		r := h.ask("1", "")
		h.openAlert(requestAlertKey(r.Request), true)
		waiter := h.waitFor(r.Request)
		if _, err := h.c.UnlockEnvironment(h.ctx, h.admin, EnvRef{"shop", "production"}, apitypes.UnlockEnvironmentRequest{Minutes: minutes}); err != nil {
			t.Fatal(err)
		}
		got := <-waiter
		if got.Status != apitypes.RequestExpired || got.Comment != unlockedComment || got.FinishedAt == nil {
			t.Fatalf("minutes=%d: after unlock: %+v", minutes, got)
		}
		h.openAlert(requestAlertKey(r.Request), false)
		if _, err := h.c.DecideRequest(h.ctx, h.admin, r.Request, true, apitypes.DecideAccessRequest{}); CodeOf(err) != apitypes.CodeConflict || h.staged() {
			t.Fatalf("minutes=%d: approve after unlock: %v", minutes, err)
		}
		if _, err := h.c.SetVariables(h.ctx, h.agent, EnvRef{"shop", "production"}, apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"A": "1"}}); err != nil {
			t.Fatalf("minutes=%d: the call again: %v", minutes, err)
		}
		if got, _ := h.c.GetRequest(h.ctx, h.admin, other); got.Status != apitypes.RequestPending {
			t.Fatalf("minutes=%d: another environment's request is %s", minutes, got.Status)
		}
	}
}

// TestRequestApproveRace: two admins approving at once run the call once.
func TestRequestApproveRace(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	r := h.ask("1", "")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = h.c.DecideRequest(h.ctx, h.admin, r.Request, true, apitypes.DecideAccessRequest{})
		})
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || CodeOf(errors.Join(errs[0], errs[1])) != apitypes.CodeConflict {
		t.Fatalf("want one approval and one conflict: %v", errs)
	}
	evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "variables.set"})
	if err != nil || len(evs) != 1 {
		t.Fatalf("ran %d times: %v", len(evs), err)
	}
}

// TestRequestCheck: checking runs a request's call through its own checks
// without running it, and says why approving would fail.
func TestRequestCheck(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t)
	le := h.ask("1", "")
	if _, err := h.c.CheckRequest(h.ctx, h.agent, le.Request); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a token checks: %v", err)
	}
	if got, err := h.c.CheckRequest(h.ctx, h.admin, le.Request); err != nil || !got.OK {
		t.Fatalf("check: %+v %v", got, err)
	}
	if h.staged() {
		t.Fatal("checking ran the call")
	}

	// A restart of a service with nothing deployed would fail there. The
	// API's replayer is the test one here.
	h.c.SetReplayer("api", h.c.replayer("test"))
	web := ServiceRef{"shop", "production", "web"}
	_, err := h.c.Restart(h.ctx, h.agent, web)
	err = h.c.FileRequest(h.ctx, h.agent, err, Call{Via: "api", Op: "restart", Title: "Restart", Args: json.RawMessage(`{}`)})
	restart, _ := errors.AsType[*LockedError](err)
	if restart == nil || restart.Request == 0 {
		t.Fatalf("restart: %v", err)
	}
	if got, err := h.c.CheckRequest(h.ctx, h.admin, restart.Request); err != nil || got.OK || got.Service != "web" || !strings.Contains(got.Reason, "no active release") {
		t.Fatalf("restart check: %+v %v", got, err)
	}
	h.deploy(web, "app:1")
	if got, err := h.c.CheckRequest(h.ctx, h.admin, restart.Request); err != nil || !got.OK {
		t.Fatalf("restart check after a deploy: %+v %v", got, err)
	}
	if rels, _ := h.c.ListReleases(h.ctx, testSystem, web, 10); len(rels) != 1 {
		t.Fatalf("checking a restart released: %d releases", len(rels))
	}
}
