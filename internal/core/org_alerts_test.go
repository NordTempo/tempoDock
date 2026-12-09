package core

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// An alert about a service is its org's: its members see it, its
// channels hear it, and another org's members can't see or resolve it.
// An alert about a server is the platform's: operators and platform
// channels only (ADR 0062).
func TestAlertsBelongToTheirOrg(t *testing.T) {
	h := newHarness(t)
	team, ops := newReceiver(h), newReceiver(h)
	h.channel(apitypes.CreateAlertChannelRequest{Name: "team", Kind: apitypes.ChannelWebhook, URL: team.srv.URL})
	h.platformChannel(apitypes.CreateAlertChannelRequest{Name: "ops", Kind: apitypes.ChannelWebhook, URL: ops.srv.URL})

	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	h.rt.FailPull(errors.New("manifest unknown"))
	h.deploy(web, "app:2")
	deploy := h.openAlert("deploy:service:1", true)
	if deploy.OrgID == nil || *deploy.OrgID != 1 {
		t.Fatalf("deploy alert org = %v, want 1", deploy.OrgID)
	}
	local, err := h.store.GetServer(h.ctx, h.c.localID)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	for range 2 {
		at = at.Add(time.Minute)
		h.c.diskAlert(h.ctx, local, apitypes.ServerUsage{Disks: []apitypes.DiskUsage{{UsedBytes: 99, TotalBytes: 100}}}, at)
	}
	if disk := h.openAlert("disk:"+itoa(local.ID), true); disk.OrgID != nil {
		t.Fatalf("disk alert org = %v, want the platform", *disk.OrgID)
	}
	// Each alert is queued for delivery just after it opens.
	team.events(t, 1)
	ops.events(t, 1)
	h.outboxSent()
	if got := titles(team); got != "Deploy of shop/production/web failed" {
		t.Errorf("the org's channel heard %q", got)
	}
	if got := titles(ops); !strings.HasPrefix(got, "Disk 99% full") || strings.Contains(got, "Deploy") {
		t.Errorf("the platform's channel heard %q", got)
	}

	member := h.in(h.member("dev@x", map[string]apitypes.Scope{"test": apitypes.ScopeRead}), "test")
	open, err := h.c.ListAlerts(h.ctx, member, false, false, 0, 0)
	if err != nil || len(open) != 1 || open[0].Kind != apitypes.AlertDeployFailed {
		t.Fatalf("a member's org alerts = %+v, %v; want the deploy alert only", open, err)
	}
	if _, err := h.c.ListAlerts(h.ctx, member, true, false, 0, 0); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a member read the platform's alerts: %v", err)
	}
	if _, err := h.c.ResolveAlert(h.ctx, member, deploy.ID); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a read member resolved an alert: %v", err)
	}

	stranger := h.in(h.member("bob@x", map[string]apitypes.Scope{"acme": apitypes.ScopeAdmin}), "acme")
	if open, _ := h.c.ListAlerts(h.ctx, stranger, false, true, 0, 0); len(open) != 0 {
		t.Fatalf("another org's admin sees %+v", open)
	}
	if _, err := h.c.ResolveAlert(h.ctx, stranger, deploy.ID); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("another org's admin resolved the alert: %v", err)
	}
	if _, err := h.c.ListAlertChannels(h.ctx, stranger, false); err != nil {
		t.Fatal(err)
	} else if chs, _ := h.c.ListAlertChannels(h.ctx, stranger, false); len(chs) != 0 {
		t.Fatalf("another org's channels = %+v", chs)
	}

	platform, err := h.c.ListAlerts(h.ctx, testSystem, true, false, 0, 0)
	if err != nil || len(platform) != 1 || platform[0].Kind != apitypes.AlertDisk {
		t.Fatalf("platform alerts = %+v, %v; want the disk alert only", platform, err)
	}
}

// titles is what a receiver heard, joined.
func titles(k *receiver) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for _, n := range k.got {
		out = append(out, n.Alert.Title)
	}
	return strings.Join(out, "; ")
}

// Migration 0070 asks for platform channels to be copied into the orgs
// operators run; the copy is made on start, sealed for its own row, so it
// delivers, and a second start makes no second copy.
func TestPlatformChannelsAreCopiedIntoOperatorOrgs(t *testing.T) {
	h := newHarness(t)
	k := newReceiver(h)
	h.platformChannel(apitypes.CreateAlertChannelRequest{Name: "ops", Kind: apitypes.ChannelWebhook, URL: k.srv.URL})
	h.exec(`INSERT INTO alert_channel_copies (channel_id, org_id) SELECT id, 1 FROM alert_channels`)
	h.restart()
	h.restart()
	h.c.AllowLoopbackAlertChannels(true)

	chs, err := h.c.ListAlertChannels(h.ctx, testSystem, false)
	if err != nil || len(chs) != 1 || chs[0].Name != "ops" {
		t.Fatalf("org channels = %+v, %v; want the copy of ops", chs, err)
	}
	if res, err := h.c.TestAlertChannel(h.ctx, testSystem, false, "ops"); err != nil || !res.OK {
		t.Fatalf("the copy doesn't deliver: %+v, %v", res, err)
	}
	if chs, _ := h.c.ListAlertChannels(h.ctx, testSystem, true); len(chs) != 1 {
		t.Fatalf("platform channels = %+v; the original stays", chs)
	}
}

// Memory and CPU alerts open once a server has been over the line for
// the configured minutes, not on one busy sample, and resolve once it is
// back under, below the hysteresis band.
func TestMemoryAndCPUAlertsNeedSustainedLoad(t *testing.T) {
	h := newHarness(t)
	srv, err := h.store.GetServer(h.ctx, h.c.localID)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	step := func(memPct, cpuPct float64) {
		at = at.Add(time.Minute)
		u := apitypes.ServerUsage{CPUPercent: cpuPct, CPUs: 4, MemoryUsedBytes: int64(memPct * (1 << 30)), MemoryTotalBytes: 100 << 30}
		h.c.memoryAlert(h.ctx, srv, u, at)
		h.c.cpuAlert(h.ctx, srv, u, at)
	}
	mem, cpu := "memory:"+itoa(srv.ID), "cpu:"+itoa(srv.ID)
	step(95, 99) // a spike
	step(40, 10)
	step(95, 99)
	h.openAlert(mem, false)
	for range 5 { // memory_minutes 5
		step(92, 99)
	}
	if a := h.openAlert(mem, true); a.Severity != string(apitypes.SeverityWarning) || a.OrgID != nil {
		t.Fatalf("memory alert = %+v", a)
	}
	step(98, 99)
	if a := h.openAlert(mem, true); a.Severity != string(apitypes.SeverityCritical) {
		t.Fatalf("memory alert = %+v, want critical", a)
	}
	h.openAlert(cpu, false) // cpu_minutes 15
	for range 10 {
		step(98, 99)
	}
	h.openAlert(cpu, true)
	step(87, 87) // under the lines, within the hysteresis
	h.openAlert(mem, true)
	h.openAlert(cpu, true)
	step(50, 20)
	h.openAlert(mem, false)
	h.openAlert(cpu, false)
}

// A token limited to an environment sees that environment's alerts, and
// not the project's others.
func TestAlertsOfATokensEnvironment(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	h.rt.FailPull(errors.New("manifest unknown"))
	h.deploy(web, "app:2")
	h.openAlert("deploy:service:1", true)

	for env, want := range map[string]int{"production": 1, "staging": 0} {
		if _, err := h.c.GetEnvironment(h.ctx, testSystem, EnvRef{"shop", env}); err != nil {
			if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: env}); err != nil {
				t.Fatal(err)
			}
		}
		tok := h.token(testSystem, apitypes.CreateTokenRequest{Name: "agent-" + env, Scope: apitypes.ScopeRead, Project: "shop", Environment: env})
		if open, err := h.c.ListAlerts(h.ctx, tok, false, false, 0, 0); err != nil || len(open) != want {
			t.Errorf("a token for shop/%s sees %d alerts (%v), want %d", env, len(open), err, want)
		}
	}
}

// resolved_since lists every alert resolved since then (in any zone),
// wherever it sits among the newest, and pages by ID like all.
func TestListResolvedAlertsSince(t *testing.T) {
	h := newHarness(t)
	start := time.Now()
	raise := func(key string, org int64, resolved time.Time) {
		h.c.raiseAlert(h.ctx, alertSignal{Key: key, Kind: apitypes.AlertServerOffline, Severity: apitypes.SeverityCritical, Title: key, Server: "pi", orgID: org}, resolved.Add(-time.Minute))
		if !resolved.IsZero() {
			h.c.resolveAlertNow(h.ctx, key, resolved)
		}
	}
	raise("old", 0, start.Add(-48*time.Hour))
	raise("today-1", 0, start.Add(-time.Hour))
	raise("org", 1, start)
	raise("today-2", 0, start)
	h.c.raiseAlert(h.ctx, alertSignal{Key: "open", Kind: apitypes.AlertServerOffline, Severity: apitypes.SeverityCritical, Title: "open", Server: "pi"}, start)

	since := start.Add(-2 * time.Hour).In(time.FixedZone("Oslo", 3600))
	first, err := h.c.ListResolvedAlerts(h.ctx, testSystem, true, since, 1, 0)
	if err != nil || len(first) != 1 || first[0].Title != "today-2" {
		t.Fatalf("first page = %+v, %v; want today-2", first, err)
	}
	rest, err := h.c.ListResolvedAlerts(h.ctx, testSystem, true, since, 10, first[0].ID)
	if err != nil || len(rest) != 1 || rest[0].Title != "today-1" {
		t.Fatalf("next page = %+v, %v; want today-1 only", rest, err)
	}
	member := h.in(h.member("dev@x", map[string]apitypes.Scope{"test": apitypes.ScopeRead}), "test")
	if _, err := h.c.ListResolvedAlerts(h.ctx, member, true, since, 0, 0); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a member read the platform's resolved alerts: %v", err)
	}
}

// A page fills past rows the actor can't see, and ends short only when no
// rows are left.
func TestPageAlertsSkipsHiddenRows(t *testing.T) {
	var rows []store.Alert
	for id := int64(10); id >= 1; id-- {
		rows = append(rows, store.Alert{ID: id})
	}
	read := func(before, n int64) ([]store.Alert, error) {
		var out []store.Alert
		for _, r := range rows {
			if r.ID < before && int64(len(out)) < n {
				out = append(out, r)
			}
		}
		return out, nil
	}
	odd := func(r store.Alert) bool { return r.ID%2 == 1 }
	ids := func(as []apitypes.Alert) (out []int64) {
		for _, a := range as {
			out = append(out, a.ID)
		}
		return out
	}
	first, err := pageAlerts(2, 0, odd, read)
	if err != nil || !slices.Equal(ids(first), []int64{9, 7}) {
		t.Fatalf("first page = %v, %v; want 9 7", ids(first), err)
	}
	last, _ := pageAlerts(2, 2, odd, read)
	if !slices.Equal(ids(last), []int64{1}) {
		t.Fatalf("last page = %v, want 1", ids(last))
	}
}
