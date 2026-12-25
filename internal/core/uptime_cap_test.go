package core

import (
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A preview's domain gets no uptime check by itself; one added by hand
// works and goes when the preview closes, since nothing reopens it.
func TestPreviewUptimeChecks(t *testing.T) {
	t.Parallel()
	h, _, _, appHook := previewHarness(t)
	h.dns.setIP("*.apps.test", "203.0.113.10")
	t0 := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	if _, err := h.deliver(appHook, "d1", prEvent{action: "opened", number: 7, sha: shaA, updated: t0}); err != nil {
		t.Fatal(err)
	}
	web := ServiceRef{"shop", "pr-7", "web"}
	if r := h.wait(web, h.waitReleases(web, 1)[0].Number); r.Status != apitypes.ReleaseActive {
		t.Fatalf("release %+v", r)
	}
	h.settled("pr-7")
	if checks, err := h.c.ListUptimeChecks(h.ctx, testSystem, web); err != nil || len(checks) != 0 {
		t.Errorf("the preview has %d automatic checks (%v), want none", len(checks), err)
	}
	if checks, err := h.c.CheckDomains(h.ctx, testSystem, web); err != nil || len(checks) != 1 {
		t.Fatalf("checks added by hand = %+v, %v", checks, err)
	}
	if _, err := h.deliver(appHook, "d2", prEvent{action: "closed", number: 7, sha: shaA, updated: t0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := h.store.DB.QueryRowContext(h.ctx, "SELECT count(*) FROM uptime_checks").Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d checks left after the preview closed, %v", left, err)
	}
}
