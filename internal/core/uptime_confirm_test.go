package core

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

// A check is down only at its failures-th failure in a row; failures on
// the interval are held back until then, retries never count, and a
// success before then is a blip that releases them as up.
func TestUptimeStep(t *testing.T) {
	type probe struct {
		up, regular bool
		step        uptimeStep
		held        int64
	}
	for name, probes := range map[string][]probe{
		"blip": {
			{false, true, stepFailing, 0},
			{false, false, stepFailing, 0},
			{true, true, stepBlip, 1},
			{true, true, stepUp, 0},
		},
		"down and back": {
			{false, true, stepFailing, 0},
			{false, false, stepFailing, 0},
			{false, true, stepDown, 1},
			{false, true, stepStillDown, 0},
			{true, true, stepRecovered, 0},
		},
	} {
		st := &checkState{state: apitypes.UptimeUnknown}
		for i, p := range probes {
			step, held, _, _ := st.step(p.up, p.regular, time.Now(), 10, 3)
			if step != p.step || held != p.held {
				t.Errorf("%s, probe %d: step %d, %d held; want %d, %d held", name, i, step, held, p.step, p.held)
			}
		}
	}
}

// uptimeEvents are a check's events of kind, oldest first.
func (h *harness) uptimeEvents(checkID int64, kind string) []store.UptimeEvent {
	h.t.Helper()
	rows, err := h.store.DB.QueryContext(h.ctx, `SELECT id, started_at, ended_at, count, error, server, other FROM uptime_events WHERE check_id = ? AND kind = ? ORDER BY id`, checkID, kind)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []store.UptimeEvent
	for rows.Next() {
		e := store.UptimeEvent{CheckID: checkID, Kind: kind}
		if err := rows.Scan(&e.ID, &e.StartedAt, &e.EndedAt, &e.Count, &e.Error, &e.Server, &e.Other); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// uptimeCounted is a check's probes in its minute rows: up and total.
func (h *harness) uptimeCounted(checkID int64) (up, total int64) {
	h.t.Helper()
	if err := h.store.DB.QueryRowContext(h.ctx, `SELECT coalesce(sum(up), 0), coalesce(sum(total), 0) FROM uptime_stats WHERE check_id = ? AND res = 60`, checkID).
		Scan(&up, &total); err != nil {
		h.t.Fatal(err)
	}
	return up, total
}

// Archiving a service stops its checks' downtime from counting: the
// open down ends, as the scheduler stops probing it.
func TestUptimeArchiveEndsDown(t *testing.T) {
	h := newHarness(t)
	h.fastUptime()
	web := h.uptimeService()
	const url = "https://shop.example.com/"
	h.rt.SetProbe(url, node.ProbeResult{Status: 502, Error: "answered 502, expected 200"})
	chk, err := h.c.AddUptimeCheck(h.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: url, CheckSettings: apitypes.CheckSettings{RetrySeconds: 10}})
	if err != nil {
		t.Fatal(err)
	}
	h.openAlert(uptimeKey(chk.ID), true)
	if _, err := h.c.ArchiveService(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the down to end", func() bool {
		d := h.uptimeEvents(chk.ID, "down")
		return len(d) == 1 && d[0].EndedAt != nil
	})
}

// Putting a service to sleep ends its checks' downs and their runs of
// failures: after waking, a failure starts a new run, so the time asleep
// never counts as down.
func TestUptimeSleepEndsRun(t *testing.T) {
	h := newHarness(t)
	web := h.uptimeService()
	chk, err := h.c.AddUptimeCheck(h.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: "https://shop.example.com/", IntervalSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	row := h.webCheck(chk)
	fail := node.ProbeResult{Status: 502, Error: "answered 502, expected 200"}
	slept := time.Now().Add(-time.Hour)
	for range row.Failures {
		h.c.recordProbe(h.ctx, row, "edge", fail, slept, true, nil)
	}
	// A probe runs as the environment goes to sleep, and the request that
	// put it to sleep is gone by the time the checks are seen to.
	h.c.uptime.mu.Lock()
	st := h.c.uptime.checks[chk.ID]
	st.running, st.probeGen = true, st.gen
	h.c.uptime.mu.Unlock()
	gone, cancel := context.WithCancel(h.ctx)
	cancel()
	h.c.resolveUptimeAlerts(gone, h.serviceID(web))
	if d := h.uptimeEvents(chk.ID, "down"); len(d) != 1 || d[0].EndedAt == nil {
		t.Fatalf("downs after sleep = %+v, want one ended", d)
	}
	if state, _ := h.c.checkStatus(chk.ID); state != apitypes.UptimeUnknown {
		t.Fatalf("state asleep = %s, want unknown", state)
	}
	// The probe from before the sleep finishes: it counts for nothing.
	if h.c.recordProbe(h.ctx, row, "edge", fail, slept, true, nil) {
		t.Fatal("a probe from before the sleep asks for a retry")
	}
	h.c.uptime.mu.Lock()
	st.running = false
	failures := st.failures
	h.c.uptime.mu.Unlock()
	if failures != 0 {
		t.Fatalf("a probe from before the sleep made %d failures", failures)
	}
	// Awake: one failure is the start of a new run, not still down.
	if !h.c.recordProbe(h.ctx, row, "edge", fail, time.Now(), true, nil) {
		t.Fatal("a first failure after waking asks for no retry")
	}
	if d := h.uptimeEvents(chk.ID, "down"); len(d) != 1 {
		t.Fatalf("downs after waking = %+v, want the one before", d)
	}
	// That failure was held back; sleeping again releases it as up.
	upBefore, totalBefore := h.uptimeCounted(chk.ID)
	h.c.resolveUptimeAlerts(h.ctx, h.serviceID(web))
	if up, total := h.uptimeCounted(chk.ID); up != upBefore+1 || total != totalBefore+1 {
		t.Fatalf("after a second sleep counted %d of %d, want %d of %d", up, total, upBefore+1, totalBefore+1)
	}
}

// A down's start or end that fails to write is written later with its
// own time: a start before the end that follows it, an end before the
// next down's start.
func TestUptimeDownWritesRetry(t *testing.T) {
	h := newHarness(t)
	web := h.uptimeService()
	chk, err := h.c.AddUptimeCheck(h.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: "https://shop.example.com/", IntervalSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	row := h.webCheck(chk)
	fail := node.ProbeResult{Status: 502, Error: "answered 502, expected 200"}
	ok := node.ProbeResult{Up: true, Status: 200}
	broken, cancel := context.WithCancel(h.ctx) // every store write fails
	cancel()
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	span := func() [][2]time.Time {
		var out [][2]time.Time
		for _, d := range h.uptimeEvents(chk.ID, "down") {
			e := time.Time{}
			if d.EndedAt != nil {
				e = d.EndedAt.UTC()
			}
			out = append(out, [2]time.Time{d.StartedAt.UTC(), e})
		}
		return out
	}

	// The start fails to write, and so does the end at minute 3; both go
	// in at minute 10, with their own times.
	for m := range row.Failures {
		h.c.recordProbe(broken, row, "edge", fail, at(int(m)), true, nil)
	}
	h.c.recordProbe(broken, row, "edge", ok, at(3), true, nil)
	if s := span(); len(s) != 0 {
		t.Fatalf("downs written with a broken store: %v", s)
	}
	h.c.recordProbe(h.ctx, row, "edge", ok, at(10), true, nil)
	if s := span(); len(s) != 1 || !s[0][0].Equal(at(0).UTC()) || !s[0][1].Equal(at(3).UTC()) {
		t.Fatalf("downs = %v, want minute 0 to 3", s)
	}

	// The next down's end fails; a down after it still gets its own row.
	for m := range row.Failures {
		h.c.recordProbe(h.ctx, row, "edge", fail, at(20+int(m)), true, nil)
	}
	h.c.recordProbe(broken, row, "edge", ok, at(25), true, nil)
	for m := range row.Failures {
		h.c.recordProbe(h.ctx, row, "edge", fail, at(30+int(m)), true, nil)
	}
	if s := span(); len(s) != 3 || !s[1][1].Equal(at(25).UTC()) || !s[2][0].Equal(at(30).UTC()) || !s[2][1].IsZero() {
		t.Fatalf("downs = %v, want minute 20 to 25 and one open from 30", s)
	}
}

// After a failure the scheduler retries retry_s later rather than an
// interval later, and the third failure makes the check down: an alert
// and a down event from the first failure. Retries don't count in the
// statistics; the failure on the interval counts as down.
func TestUptimeRetriesUntilDown(t *testing.T) {
	h := newHarness(t)
	h.fastUptime() // a second is a millisecond
	web := h.uptimeService()
	const url = "https://shop.example.com/health"
	h.rt.SetProbe(url, node.ProbeResult{Status: 502, Error: "answered 502, expected 200"})
	// Probed every 3.6 s, retried every 10 ms.
	chk, err := h.c.AddUptimeCheck(h.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: url, IntervalSeconds: 3600,
		CheckSettings: apitypes.CheckSettings{RetrySeconds: 10}})
	if err != nil {
		t.Fatal(err)
	}
	h.openAlert(uptimeKey(chk.ID), true)
	// However slow the runner, the two retries are the only probes not
	// counted: the first on the interval and any after the down count,
	// all as down. Read until the counts and the probes agree.
	var probes int
	var up, total int64
	eventually(t, "the probes on the interval counted", func() bool {
		probes = len(h.rt.Probed())
		up, total = h.uptimeCounted(chk.ID)
		return probes >= 3 && total == int64(probes-2) && probes == len(h.rt.Probed())
	})
	if up != 0 {
		t.Fatalf("counted %d of %d up after %d probes, want all down", up, total, probes)
	}
	downs := h.uptimeEvents(chk.ID, "down")
	if len(downs) != 1 || downs[0].EndedAt != nil {
		t.Fatalf("downs = %+v, want one open", downs)
	}
	h.rt.SetProbe(url, node.ProbeResult{Up: true, Status: 200})
	h.waitState(web, chk.ID, apitypes.UptimeUp)
	eventually(t, "the down to end", func() bool {
		d := h.uptimeEvents(chk.ID, "down")
		return len(d) == 1 && d[0].EndedAt != nil && !d[0].EndedAt.Before(d[0].StartedAt)
	})
}

// A failure that stops before the check is down is a blip: no alert,
// its probes count as up, and it is in the check's history.
func TestUptimeBlipsDontCount(t *testing.T) {
	h := newHarness(t)
	web := h.uptimeService()
	chk, err := h.c.AddUptimeCheck(h.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: "https://shop.example.com/", IntervalSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	row := h.webCheck(chk)
	fail := node.ProbeResult{Status: 502, Error: "answered 502, expected 200"}
	ok := node.ProbeResult{Up: true, Status: 200}
	if !h.c.recordProbe(h.ctx, row, "edge", fail, time.Now(), true, nil) {
		t.Fatal("a first failure asks for no retry")
	}
	if _, total := h.uptimeCounted(chk.ID); total != 0 {
		t.Fatalf("a failure not yet confirmed counted: %d", total)
	}
	h.c.recordProbe(h.ctx, row, "edge", fail, time.Now(), false, nil)
	h.c.recordProbe(h.ctx, row, "edge", ok, time.Now(), true, nil)
	if up, total := h.uptimeCounted(chk.ID); up != 2 || total != 2 {
		t.Fatalf("after a blip: %d of %d up, want 2 of 2", up, total)
	}
	got := h.waitState(web, chk.ID, apitypes.UptimeUp)
	if got.Uptime24h == nil || *got.Uptime24h != 100 || len(got.Incidents) != 0 {
		t.Fatalf("after a blip = %+v", got)
	}
	if hs := got.History; len(hs) != 1 || hs[0].Kind != apitypes.UptimeBlip || hs[0].Server != "edge" || hs[0].Error != fail.Error {
		t.Fatalf("history = %+v, want one blip", hs)
	}
	// A second blip soon after is counted into the first.
	h.c.recordProbe(h.ctx, row, "edge", fail, time.Now(), true, nil)
	h.c.recordProbe(h.ctx, row, "edge", ok, time.Now(), true, nil)
	if b := h.uptimeEvents(chk.ID, "blip"); len(b) != 1 || b[0].Count != 2 {
		t.Fatalf("blips = %+v, want one counted twice", b)
	}
	h.openAlert(uptimeKey(chk.ID), false)
}

// With a second server, the failure that would make a check down is
// repeated from it first; when that one passes, the failure was the
// prober's: a probe problem in the history, no alert, no downtime.
func TestUptimeConfirmFromAnotherServer(t *testing.T) {
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"edge", false, false, 8})
	edge := p.ids["edge"]
	p.nodes.add(edge, p.rts[edge], remote.Hello{Protocol: remote.Protocol})
	p.opts.UptimeSecond = time.Millisecond
	p.restart()
	web := p.uptimeService()
	const url = "https://shop.example.com/"
	p.rts[edge].SetProbe(url, node.ProbeResult{Error: "connection timed out"})
	p.rt.SetProbe(url, node.ProbeResult{Up: true, Status: 200})
	chk, err := p.c.AddUptimeCheck(p.ctx, testSystem, web, apitypes.AddUptimeCheckRequest{URL: url,
		CheckSettings: apitypes.CheckSettings{FailuresBeforeDown: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if chk.Server != "edge" || chk.ConfirmFrom != p.c.localName() || chk.ConfirmUnavailable != "" {
		t.Fatalf("probed from %q, confirmed from %q (%q)", chk.Server, chk.ConfirmFrom, chk.ConfirmUnavailable)
	}
	eventually(t, "a probe problem", func() bool { return len(p.uptimeEvents(chk.ID, "probe_problem")) > 0 })
	got := p.waitState(web, chk.ID, apitypes.UptimeUp)
	if hs := got.History; len(hs) == 0 || hs[0].Kind != apitypes.UptimeProbeProblem || hs[0].Server != "edge" || hs[0].Other != p.c.localName() {
		t.Fatalf("history = %+v", hs)
	}
	if len(p.uptimeEvents(chk.ID, "down")) != 0 || got.Uptime24h == nil || *got.Uptime24h != 100 {
		t.Fatalf("a probe problem counted as down: %+v", got)
	}
	p.openAlert(uptimeKey(chk.ID), false)

	// Without confirming, the same failure is down.
	if _, err := p.c.UpdateUptimeCheck(p.ctx, testSystem, web, chk.ID, apitypes.UpdateUptimeCheckRequest{
		CheckSettings: apitypes.CheckSettings{ConfirmElsewhere: new(false)}}); err != nil {
		t.Fatal(err)
	}
	p.openAlert(uptimeKey(chk.ID), true)
}

// A status page colours its days by confirmed downs and counts them for
// its percentages: a day's minutes down, and nothing for a day with
// probes but no down, failed probes or not.
func TestStatusDaysFromDowns(t *testing.T) {
	h, checks := statusHarness(t)
	if _, err := h.c.CreateStatusPage(h.ctx, testSystem, apitypes.CreateStatusPageRequest{Slug: "acme"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetStatusComponents(h.ctx, testSystem, "acme", apitypes.SetStatusComponentsRequest{Components: []apitypes.StatusComponentInput{
		{Name: "Web", Sources: []apitypes.StatusSourceRef{{Service: "shop/production/web"}}}}}); err != nil {
		t.Fatal(err)
	}
	p, err := h.store.GetStatusPage(h.ctx, store.GetStatusPageParams{OrgID: 1, Slug: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	today := at.Truncate(24 * time.Hour)
	// Yesterday: probes, one of them failed, and 3 minutes down on each
	// check at once (counted once); the day before: probes and 10
	// minutes down.
	y, b := today.Add(-24*time.Hour), today.Add(-48*time.Hour)
	if _, err := h.store.DB.ExecContext(h.ctx, `INSERT INTO uptime_stats (check_id, res, at, up, total, latency_ms_sum) VALUES
		(?, 3600, ?, 9, 10, 0), (?, 3600, ?, 10, 10, 0)`, checks[0].ID, y.Unix()+3600, checks[0].ID, b.Unix()+3600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct {
		check      int64
		start, end time.Time
	}{
		{checks[0].ID, y.Add(time.Hour), y.Add(time.Hour + 3*time.Minute)},
		{checks[1].ID, y.Add(time.Hour + time.Minute), y.Add(time.Hour + 2*time.Minute)},
		{checks[0].ID, b.Add(time.Hour), b.Add(time.Hour + 10*time.Minute)},
	} {
		if _, err := h.store.DB.ExecContext(h.ctx, `INSERT INTO uptime_events (check_id, kind, started_at, ended_at) VALUES (?, 'down', ?, ?)`, d.check, d.start, d.end); err != nil {
			t.Fatal(err)
		}
	}
	comps, err := h.c.computeStatus(h.ctx, p, nil, at, nil)
	if err != nil {
		t.Fatal(err)
	}
	days := comps[0].days
	yd, bd := days[len(days)-2], days[len(days)-3]
	if !yd.Outage || yd.DownMinutes != 3 || yd.Uptime == nil || math.Abs(*yd.Uptime-100*(1-180.0/86400)) > 1e-9 {
		t.Errorf("yesterday = %+v, want 3 minutes down", yd)
	}
	if !bd.Outage || bd.DownMinutes != 10 {
		t.Errorf("the day before = %+v, want 10 minutes down", bd)
	}
	if d := days[len(days)-4]; d.Uptime != nil || d.Outage {
		t.Errorf("a day without probes = %+v", d)
	}
}

// An archived service's downtime stops counting on status pages at the
// archive, however late its down is ended (the scheduler's next reload,
// or not at all when that write fails).
func TestStatusDownStopsAtArchive(t *testing.T) {
	h, checks := statusHarness(t)
	if _, err := h.c.CreateStatusPage(h.ctx, testSystem, apitypes.CreateStatusPageRequest{Slug: "acme"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetStatusComponents(h.ctx, testSystem, "acme", apitypes.SetStatusComponentsRequest{Components: []apitypes.StatusComponentInput{
		{Name: "Web", Sources: []apitypes.StatusSourceRef{{Service: "shop/production/web"}}}}}); err != nil {
		t.Fatal(err)
	}
	p, err := h.store.GetStatusPage(h.ctx, store.GetStatusPageParams{OrgID: 1, Slug: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	// Down from an hour ago, still open; the service archived 40 minutes
	// ago.
	if _, err := h.store.DB.ExecContext(h.ctx, `INSERT INTO uptime_events (check_id, kind, started_at) VALUES (?, 'down', ?)`, checks[0].ID, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, `UPDATE services SET archived_at = ? WHERE name = 'web'`, at.Add(-40*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// A down a last probe recorded after the archive counts nothing.
	if _, err := h.store.DB.ExecContext(h.ctx, `INSERT INTO uptime_events (check_id, kind, started_at) VALUES (?, 'down', ?)`, checks[1].ID, at.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	comps, err := h.c.computeStatus(h.ctx, p, nil, at, nil)
	if err != nil {
		t.Fatal(err)
	}
	minutes := 0
	for _, d := range comps[0].days {
		minutes += d.DownMinutes
	}
	if minutes < 19 || minutes > 20 {
		t.Fatalf("%d minutes down, want the 20 before the archive", minutes)
	}
	// Alone, the down recorded after the archive leaves no downtime.
	if _, err := h.store.DB.ExecContext(h.ctx, `DELETE FROM uptime_events WHERE check_id = ?`, checks[0].ID); err != nil {
		t.Fatal(err)
	}
	if comps, err = h.c.computeStatus(h.ctx, p, nil, at, nil); err != nil {
		t.Fatal(err)
	}
	for _, d := range comps[0].days {
		if d.Outage || d.DownMinutes != 0 {
			t.Fatalf("%+v: a down after the archive counted", d)
		}
	}
}
