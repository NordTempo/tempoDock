package core

import (
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// servicesMove writes down a move of service to project club, at its stop
// step, and answers with what ends it.
func (h *harness) servicesMove(service ServiceRef) (end func()) {
	h.t.Helper()
	ss, err := h.c.loadService(h.ctx, 1, service)
	if err != nil {
		h.t.Fatal(err)
	}
	to, err := h.c.loadEnv(h.ctx, 1, clubProduction)
	if err != nil {
		h.t.Fatal(err)
	}
	m, err := h.store.CreateEnvironmentMove(h.ctx, store.CreateEnvironmentMoveParams{
		EnvironmentID: ss.env.ID, FromServerID: ss.env.ServerID, ToServerID: ss.env.ServerID, CreatedBy: "test", StartedAt: now(),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.exec("UPDATE environment_moves SET to_environment_id = ?, step = 'stop' WHERE id = ?", to.env.ID, m.ID)
	if err := h.store.AddEnvironmentMoveService(h.ctx, store.AddEnvironmentMoveServiceParams{MoveID: m.ID, ServiceID: ss.svc.ID}); err != nil {
		h.t.Fatal(err)
	}
	return func() {
		h.t.Helper()
		if err := h.store.FinishEnvironmentMove(h.ctx, store.FinishEnvironmentMoveParams{
			Status: string(apitypes.MoveSucceeded), Step: string(apitypes.MoveDone), FinishedAt: new(now()), ID: m.ID,
		}); err != nil {
			h.t.Fatal(err)
		}
		h.c.signalMoveEnded()
	}
}

// While services move between two projects, nothing changes what the two
// environments are, and what the move doesn't touch goes on.
func TestBothEnvironmentsWaitForAMoveOfServices(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	worker := h.service("worker", apitypes.CreateServiceRequest{})
	h.club()
	h.deploy(web, "web:1")
	h.deploy(worker, "worker:1")
	if _, err := h.c.CreateService(h.ctx, testSystem, clubProduction, apitypes.CreateServiceRequest{Name: "site"}); err != nil {
		t.Fatal(err)
	}
	site := in(clubProduction, "site")
	h.deploy(site, "site:1")
	end := h.servicesMove(web)

	for _, ref := range []ServiceRef{worker, site} {
		changes := map[string]func() error{
			"rename the environment": func() error {
				_, err := h.c.RenameEnvironment(h.ctx, testSystem, ref.Env(), apitypes.RenameEnvironmentRequest{Name: "live"})
				return err
			},
			"delete the environment": func() error {
				_, err := h.c.DeleteEnvironment(h.ctx, testSystem, ref.Env(), apitypes.DeleteEnvironmentRequest{Confirm: ref.Environment})
				return err
			},
			"rename a service": func() error {
				_, err := h.c.RenameService(h.ctx, testSystem, ref, apitypes.RenameServiceRequest{Name: "other"})
				return err
			},
			"stop a service": func() error {
				_, err := h.c.StopService(h.ctx, testSystem, ref)
				return err
			},
		}
		for what, change := range changes {
			if err := change(); err == nil || !strings.Contains(err.Error(), "services move out of ") {
				t.Errorf("%s in %s: %v", what, ref.Env(), err)
			}
		}
		if err := h.c.moveHolds(h.ctx, h.scope(ref), "run a command"); err != nil {
			t.Errorf("a command in %s, which stays: %v", ref, err)
		}
	}
	wantCode(t, "a command in what moves", h.c.moveHolds(h.ctx, h.scope(web), "run a command"), apitypes.CodeConflict)

	o, err := h.c.Overview(h.ctx, testSystem, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if o.Environments[0].Environment.Moving {
		t.Error("the environment reads as moving to another server")
	}
	end()
	if _, err := h.c.StopService(h.ctx, testSystem, worker); err != nil {
		t.Errorf("after the move: %v", err)
	}
}

// A deploy waits for the move. That of a service that stays goes on; that of
// one that went to the other project fails and says so, since it has the
// settings of the one it left.
func TestDeployWaitsForAMoveOfServices(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	worker := h.service("worker", apitypes.CreateServiceRequest{})
	h.club()
	stale := h.scope(web)
	end := h.servicesMove(web)
	for _, ref := range []ServiceRef{web, worker} {
		if _, err := h.c.DeployImage(h.ctx, testSystem, ref, apitypes.DeployImageRequest{Image: "app:1"}); err != nil {
			t.Fatal(err)
		}
		eventually(t, ref.Service+"'s deploy to wait", func() bool {
			r, err := h.c.GetRelease(h.ctx, testSystem, ref, 1)
			return err == nil && slices.ContainsFunc(r.Events, func(e apitypes.ReleaseEvent) bool {
				return strings.HasPrefix(e.Message, "Waiting for a move of services")
			})
		})
	}
	site := h.putIn(web, "site")
	end()
	if r := h.wait(worker, 1); r.Status != apitypes.ReleaseActive {
		t.Errorf("the deploy of what stays is %s: %s", r.Status, r.Error)
	}
	if r := h.wait(site, 1); r.Status != apitypes.ReleaseFailed || !strings.Contains(r.Error, "moved to another project first") {
		t.Errorf("the deploy of what went is %s: %s", r.Status, r.Error)
	}

	err := h.store.Tx(h.ctx, func(q *store.Queries) error {
		_, _, err := h.c.createRelease(h.ctx, q, testSystem, stale, releaseSpec{source: apitypes.SourceImage, imageRef: "app:2"}, h.c.liveVars(q, stale.envScope))
		return err
	})
	wantCode(t, "a deploy from where it was", err, apitypes.CodeConflict)
}

// What began before a service went to the other project leaves it alone
// there.
func TestWhatBeganBeforeAMoveOfServices(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.club()
	h.deploy(web, "web:1")
	stale := h.scope(web)
	site := h.putIn(web, "site")
	err := h.store.Tx(h.ctx, func(q *store.Queries) error {
		_, _, err := archiveTx(h.ctx, q, stale)
		return err
	})
	wantCode(t, "archive", err, apitypes.CodeConflict)
	_, err = h.c.openRun(h.ctx, testSystem, stale, runSpec{command: "true", timeout: 60, trigger: apitypes.TriggerCommand})
	wantCode(t, "a command", err, apitypes.CodeConflict)
	if h.scope(site).svc.ArchivedAt != nil {
		t.Error("it is archived")
	}
}

// A service that stays, and was stopped halfway by a restart of Dock, starts
// again beside the move. One that moves is the move's to start.
func TestStartAgainBesideAMoveOfServices(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	worker := h.service("worker", apitypes.CreateServiceRequest{})
	h.club()
	h.deploy(web, "web:1")
	h.deploy(worker, "worker:1")
	defer h.servicesMove(web)()
	for _, ref := range []ServiceRef{web, worker} {
		id := h.scope(ref).svc.ID
		if err := h.store.AddEnsureRunning(h.ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := h.c.startInterruptedHeld(h.ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := h.store.ListEnsureRunning(h.ctx, h.c.localID); err != nil || !slices.Equal(left, []int64{h.scope(web).svc.ID}) {
		t.Errorf("still to start: %v, %v", left, err)
	}
}

func (h *harness) scope(ref ServiceRef) svcScope {
	h.t.Helper()
	ss, err := h.c.loadService(h.ctx, 1, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	return ss
}
