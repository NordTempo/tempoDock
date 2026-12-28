//go:build !integration

package core

import (
	"strconv"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
)

// TestPITRSurvivesACrashDuringADeploy: a database whose deploy a crash cut
// into starts again with its archiving on.
func TestPITRSurvivesACrashDuringADeploy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.templateDB("db", apitypes.TemplatePostgres)
	h.offBoxBackups()
	if _, err := h.c.SetPITR(h.ctx, testSystem, db, setPITR(true, 7)); err != nil {
		t.Fatal(err)
	}
	if rel := h.wait(db, 2); rel.Status != apitypes.ReleaseActive {
		t.Fatalf("release 2: %s (%s)", rel.Status, rel.Error)
	}
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}

	release := h.rt.HoldHealthChecks()
	t.Cleanup(release)
	rel, err := h.c.Restart(h.ctx, testSystem, db)
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(db, rel.Number, apitypes.ReleaseHealthChecking)
	h.crash()

	var running int
	for _, name := range h.rt.Running() {
		spec, _ := h.rt.Spec(name)
		if spec.Labels.Service != strconv.FormatInt(ss.svc.ID, 10) {
			continue
		}
		running++
		if !pitr.Archives(spec, ss.svc.ID) {
			t.Errorf("%s runs without archiving", name)
		}
	}
	if running == 0 {
		t.Error("the database isn't running")
	}
}
