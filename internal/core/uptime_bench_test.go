package core

import (
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// benchChecks adds n uptime checks to svc-00 straight to the store (the
// scheduler doesn't know them) and gives them a state, as the scheduler
// would.
func benchChecks(b *testing.B, bc *benchCore, n int) []store.ListUptimeScheduleRow {
	b.Helper()
	ss, err := bc.c.loadService(bc.ctx, 1, ServiceRef{"big", "production", "svc-00"})
	if err != nil {
		b.Fatal(err)
	}
	out := make([]store.ListUptimeScheduleRow, n)
	for i := range out {
		r, err := bc.c.store.CreateUptimeCheck(bc.ctx, store.CreateUptimeCheckParams{
			ServiceID: &ss.svc.ID, Url: "https://svc-00.example.com/health", ExpectStatus: 200, IntervalS: 30, TimeoutMs: 10000, CreatedAt: now(), CreatedBy: "bench",
		})
		if err != nil {
			b.Fatal(err)
		}
		out[i] = store.ListUptimeScheduleRow{
			ID: r.ID, ServiceID: ss.svc.ID, Url: r.Url, ExpectStatus: r.ExpectStatus, IntervalS: r.IntervalS, TimeoutMs: r.TimeoutMs,
			Failures: r.Failures, RetryS: r.RetryS, SlowMs: r.SlowMs, Confirm: r.Confirm,
			ServerID: ss.env.ServerID, EnvironmentID: ss.env.ID, ProjectID: ss.project.ID, OrgID: ss.project.OrgID,
			Project: ss.project.Name, Environment: ss.env.Name, Service: ss.svc.Name,
		}
		bc.c.uptime.Seed(r.ID, apitypes.UptimeUnknown)
	}
	return out
}
