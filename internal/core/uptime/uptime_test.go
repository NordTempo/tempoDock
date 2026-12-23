package uptime

import (
	"container/heap"
	"context"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/core/scope"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// fakeHost is a Host that does everything in place.
type fakeHost struct{}

func (fakeHost) LocalName() string                                   { return "cp" }
func (fakeHost) Runtime(int64) node.Runtime                          { return nil }
func (fakeHost) Protocol(int64) int                                  { return 0 }
func (fakeHost) ServerLabel(name string, _ bool) string              { return name }
func (fakeHost) Asleep(int64) bool                                   { return false }
func (fakeHost) Muted(int64, int64) bool                             { return false }
func (fakeHost) Publish(store.ListUptimeScheduleRow, apitypes.Event) {}
func (fakeHost) Go(_ string, fn func())                              { go fn() }

func (fakeHost) ProbeKey(int64, apitypes.AccessMode, []byte) ([]byte, error) { return nil, nil }

func (fakeHost) LookupIP(context.Context, string) ([]netip.Addr, error) { return nil, nil }

func (fakeHost) WatchServers() (<-chan struct{}, func()) { return nil, func() {} }

// alertHost is an alerts.Host that sends nothing.
type alertHost struct{}

func (alertHost) ProjectName(_ int64, name string) string                { return name }
func (alertHost) EnvironmentName(_ int64, name string) string            { return name }
func (alertHost) Muted(alerts.Signal) int64                              { return 0 }
func (alertHost) Publish(store.Alert)                                    {}
func (alertHost) Opened(context.Context, store.Alert)                    {}
func (alertHost) Resolved(context.Context, store.Alert)                  {}
func (alertHost) Notify(context.Context, store.Alert, string, time.Time) {}

// fixture is a Service on a fresh store with service shop/production/web.
type fixture struct {
	t   testing.TB
	ctx context.Context
	st  *store.Store
	s   *Service
	web scope.Service
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	srv, err := st.CreateServer(ctx, store.CreateServerParams{Name: "cp", Local: true, AcceptsProduction: true, AcceptsNonProduction: true})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(ctx, store.CreateProjectParams{OrgID: 1, Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	e, err := st.CreateEnvironment(ctx, store.CreateEnvironmentParams{ProjectID: p.ID, Name: "production", Kind: "production", ServerID: srv.ID})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := st.CreateService(ctx, store.CreateServiceParams{EnvironmentID: e.ID, Name: "web", Image: "web", Port: 3000})
	if err != nil {
		t.Fatal(err)
	}
	al := alerts.New(alerts.Deps{Store: st, Log: discard(), Host: alertHost{}})
	s := New(Deps{Store: st, Log: discard(), Host: fakeHost{}, Alerts: al})
	return &fixture{t: t, ctx: ctx, st: st, s: s, web: scope.Service{Project: p, Env: e, Svc: svc}}
}

// check adds a check of web straight to the store, with the state the
// scheduler would give it, and returns its schedule row.
func (f *fixture) check() store.ListUptimeScheduleRow {
	f.t.Helper()
	r, err := f.st.CreateUptimeCheck(f.ctx, store.CreateUptimeCheckParams{
		ServiceID: &f.web.Svc.ID, Url: "https://shop.example.com/", ExpectStatus: 200, IntervalS: 3600, TimeoutMs: 10000,
		Failures: DefaultFailures, RetryS: int64(DefaultRetry / time.Second), CreatedAt: now(), CreatedBy: "test",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.s.Seed(r.ID, apitypes.UptimeUnknown)
	return store.ListUptimeScheduleRow{
		ID: r.ID, ServiceID: f.web.Svc.ID, Url: r.Url, ExpectStatus: r.ExpectStatus, IntervalS: r.IntervalS, TimeoutMs: r.TimeoutMs,
		Failures: r.Failures, RetryS: r.RetryS, SlowMs: r.SlowMs, Confirm: r.Confirm,
		ServerID: f.web.Env.ServerID, EnvironmentID: f.web.Env.ID, ProjectID: f.web.Project.ID, OrgID: f.web.Project.OrgID,
		Project: f.web.Project.Name, Environment: f.web.Env.Name, Service: f.web.Svc.Name,
	}
}

// downs are a check's down events, oldest first.
func (f *fixture) downs(checkID int64) []store.UptimeEvent {
	f.t.Helper()
	rows, err := f.st.DB.QueryContext(f.ctx, `SELECT id, started_at, ended_at FROM uptime_events WHERE check_id = ? AND kind = 'down' ORDER BY id`, checkID)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []store.UptimeEvent
	for rows.Next() {
		e := store.UptimeEvent{CheckID: checkID, Kind: "down"}
		if err := rows.Scan(&e.ID, &e.StartedAt, &e.EndedAt); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// counted is a check's probes in its minute rows: up and total.
func (f *fixture) counted(checkID int64) (up, total int64) {
	f.t.Helper()
	if err := f.st.DB.QueryRowContext(f.ctx, `SELECT coalesce(sum(up), 0), coalesce(sum(total), 0) FROM uptime_stats WHERE check_id = ? AND res = 60`, checkID).
		Scan(&up, &total); err != nil {
		f.t.Fatal(err)
	}
	return up, total
}

// A check is down only at its failures-th failure in a row; failures on
// the interval are held back until then, retries never count, and a
// success before then is a blip that releases them as up.
func TestStep(t *testing.T) {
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

// A wildcard domain names no page to check, so it gets no auto check.
func TestDomainChecksSkipWildcards(t *testing.T) {
	at := time.Now()
	if got := uncheckedHosts([]store.Domain{{Hostname: "*.tempo.run", VerifiedAt: &at}}, nil); len(got) != 0 {
		t.Errorf("uptime checks of a wildcard: %+v", got)
	}
}

// slotHost starts probes that never end by themselves.
type slotHost struct{ fakeHost }

func (slotHost) Go(string, func()) {}

// With an organization's slots taken, due checks wait in line instead of
// missing the round: an hour of 100 checks every minute, 30 of them
// hanging for 10 seconds, needs more than its 2 slots give (about 160
// seconds a round), and still each check gets its turn every round. The
// scheduler wakes only for a due check or a freed slot.
func TestDueChecksWaitInLine(t *testing.T) {
	const checks, hanging = 100, 30
	s := New(Deps{Host: slotHost{}, Log: discard()})
	start := time.Now()
	var h entries
	for id := range int64(checks) {
		heap.Push(&h, &entry{chk: store.ListUptimeScheduleRow{ID: id, OrgID: 1}, interval: time.Minute, due: start.Add(spread(id, time.Minute))})
		s.checks[id] = &checkState{}
	}
	ends, last, longest := map[int64]time.Time{}, map[int64]time.Time{}, time.Duration(0)
	var waiting []*entry
	probes, wakes := 0, 0
	for at := h[0].next(); at.Sub(start) < time.Hour; wakes++ {
		for id, end := range ends {
			if !end.After(at) {
				delete(ends, id)
				s.checks[id].running = false
				s.inFlight--
				s.orgInFlight[1]--
			}
		}
		waiting = s.probeDue(t.Context(), &h, waiting, []store.Server{{Local: true}}, at)
		for id, st := range s.checks {
			if _, known := ends[id]; !st.running || known {
				continue
			}
			took := 300 * time.Millisecond
			if id < hanging {
				took = 10 * time.Second
			}
			ends[id] = at.Add(took)
			if prev, ok := last[id]; ok {
				longest = max(longest, at.Sub(prev))
			}
			last[id] = at
			probes++
		}
		if len(ends) > orgProbes {
			t.Fatalf("%d probes run at once, want at most %d", len(ends), orgProbes)
		}
		var next time.Time
		if len(h) > 0 {
			next = h[0].next()
		}
		for _, end := range ends {
			if len(waiting) > 0 && (next.IsZero() || end.Before(next)) {
				next = end
			}
		}
		at = next
	}
	for id := range int64(checks) {
		if at := last[id]; at.Before(start.Add(55 * time.Minute)) {
			t.Errorf("check %d was last probed %s in", id, at.Sub(start))
		}
	}
	if longest > 4*time.Minute {
		t.Errorf("a check waited %s between probes", longest)
	}
	if most := 60*checks + probes; wakes > most {
		t.Errorf("%d wake-ups for %d probes, want at most %d", wakes, probes, most)
	}
	t.Logf("%d probes, %d wake-ups, longest %s", probes, wakes, longest)
}

// A retry that waited in line past its check's next due time is that
// round's probe, so it counts in the statistics.
func TestLateRetryIsTheRegularProbe(t *testing.T) {
	s := New(Deps{Host: slotHost{}, Log: discard()})
	at := time.Now()
	e := &entry{chk: store.ListUptimeScheduleRow{ID: 1, OrgID: 1}, interval: time.Minute, retry: at.Add(-time.Minute), due: at.Add(-time.Second)}
	s.checks[1] = &checkState{}
	var h entries
	if left := s.probeDue(t.Context(), &h, []*entry{e}, []store.Server{{Local: true}}, at); len(left) != 0 || !h[0].next().Equal(at.Add(59*time.Second)) {
		t.Fatalf("%d waiting, next probe in %s, want the round after in 59s", len(left), h[0].next().Sub(at))
	}
}

// A probe that ends wakes the scheduler when a check waits for its slot,
// and only then.
func TestEndedProbeWakesTheLine(t *testing.T) {
	f := newFixture(t)
	probe := func(id int64) *entry {
		f.s.checks[id] = &checkState{}
		return &entry{chk: store.ListUptimeScheduleRow{ID: id, OrgID: 1, Url: "https://shop.example.com/"}}
	}
	running, waiting := probe(1), probe(2)
	end := func() (woke bool) {
		f.s.inFlight, f.s.orgInFlight[1] = orgProbes, orgProbes
		if f.s.startProbe(f.ctx, waiting, nil, true) {
			t.Fatal("a probe started past the organization's slots")
		}
		f.s.runProbe(f.ctx, running, store.Server{Local: true}, nil, true)
		select {
		case <-f.s.wake:
			return true
		default:
			return false
		}
	}
	if !end() {
		t.Error("no wake-up with a check waiting")
	}
	f.s.runProbe(f.ctx, running, store.Server{Local: true}, nil, true)
	if len(f.s.wake) != 0 {
		t.Error("a wake-up with no check waiting")
	}
}

// Putting a service to sleep ends its checks' downs and their runs of
// failures: after waking, a failure starts a new run, so the time asleep
// never counts as down.
func TestSleepEndsRun(t *testing.T) {
	f := newFixture(t)
	row := f.check()
	fail := node.ProbeResult{Status: 502, Error: "answered 502, expected 200"}
	slept := time.Now().Add(-time.Hour)
	for range row.Failures {
		f.s.RecordProbe(f.ctx, row, "edge", fail, slept, true)
	}
	// A probe runs as the environment goes to sleep, and the request that
	// put it to sleep is gone by the time the checks are seen to.
	f.s.mu.Lock()
	st := f.s.checks[row.ID]
	st.running, st.probeGen = true, st.gen
	f.s.mu.Unlock()
	gone, cancel := context.WithCancel(f.ctx)
	cancel()
	f.s.Slept(gone, f.web.Svc.ID)
	if d := f.downs(row.ID); len(d) != 1 || d[0].EndedAt == nil {
		t.Fatalf("downs after sleep = %+v, want one ended", d)
	}
	if state, _ := f.s.Status(row.ID); state != apitypes.UptimeUnknown {
		t.Fatalf("state asleep = %s, want unknown", state)
	}
	// The probe from before the sleep finishes: it counts for nothing.
	if f.s.RecordProbe(f.ctx, row, "edge", fail, slept, true) {
		t.Fatal("a probe from before the sleep asks for a retry")
	}
	f.s.mu.Lock()
	st.running = false
	failures := st.failures
	f.s.mu.Unlock()
	if failures != 0 {
		t.Fatalf("a probe from before the sleep made %d failures", failures)
	}
	// Awake: one failure is the start of a new run, not still down.
	if !f.s.RecordProbe(f.ctx, row, "edge", fail, time.Now(), true) {
		t.Fatal("a first failure after waking asks for no retry")
	}
	if d := f.downs(row.ID); len(d) != 1 {
		t.Fatalf("downs after waking = %+v, want the one before", d)
	}
	// That failure was held back; sleeping again releases it as up.
	upBefore, totalBefore := f.counted(row.ID)
	f.s.Slept(f.ctx, f.web.Svc.ID)
	if up, total := f.counted(row.ID); up != upBefore+1 || total != totalBefore+1 {
		t.Fatalf("after a second sleep counted %d of %d, want %d of %d", up, total, upBefore+1, totalBefore+1)
	}
}

func TestRollsUpHoursAndTrims(t *testing.T) {
	f := newFixture(t)
	chk := f.check()

	// now is 00:00:30 on day 40. The hour before last had 3 of 4 probes
	// up over two minutes, the last hour 1 of 1; minute rows from a day
	// ago and hour rows from 31 days ago are past their retention.
	day := int64(40 * 24 * 3600)
	now := time.Unix(day+30, 0)
	probe := func(at int64, up int64) {
		if err := f.st.AddUptimeProbe(f.ctx, store.AddUptimeProbeParams{CheckID: chk.ID, At: at, Up: up, Total: 1, LatencyMsSum: 100}); err != nil {
			t.Fatal(err)
		}
	}
	probe(day-7200, 1)
	probe(day-7200, 1)
	probe(day-7200+60, 1)
	probe(day-7200+60, 0)
	probe(day-60, 1)
	probe(day-KeepMinute-60, 1)
	if _, err := f.st.DB.Exec("INSERT INTO uptime_stats (check_id, res, at, up, total, latency_ms_sum) VALUES (?, 3600, ?, 1, 1, 1)", chk.ID, day-31*24*3600); err != nil {
		t.Fatal(err)
	}
	// Events: a blip past its 7 days goes, a down of the same age stays
	// (status pages show 90 days), and one past 90 days goes.
	for _, e := range []struct {
		kind string
		age  time.Duration
	}{{"blip", 8 * 24 * time.Hour}, {"blip", time.Hour}, {"down", 8 * 24 * time.Hour}, {"down", 91 * 24 * time.Hour}} {
		at := now.Add(-e.age).UTC()
		if _, err := f.st.DB.Exec("INSERT INTO uptime_events (check_id, kind, started_at, ended_at) VALUES (?, ?, ?, ?)", chk.ID, e.kind, at, at); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(res int64) map[int64][2]int64 {
		t.Helper()
		r, err := f.st.DB.Query("SELECT at, up, total FROM uptime_stats WHERE check_id = ? AND res = ?", chk.ID, res)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		out := map[int64][2]int64{}
		for r.Next() {
			var at, up, total int64
			if err := r.Scan(&at, &up, &total); err != nil {
				t.Fatal(err)
			}
			out[at] = [2]int64{up, total}
		}
		return out
	}

	// At 00:00:30 the last hour isn't a minute past its end: only the one
	// before is rolled up.
	end, err := f.s.rollUp(f.ctx, now, 0)
	if err != nil || end != day-3600 {
		t.Fatalf("rolled up to %d, %v; want %d", end, err, day-3600)
	}
	hours := rows(Hour)
	if len(hours) != 1 || hours[day-7200] != [2]int64{3, 4} {
		t.Fatalf("hour rows at 00:00:30 = %v", hours)
	}
	if minutes := rows(Minute); len(minutes) != 3 {
		t.Fatalf("minute rows after the trim = %v", minutes)
	}
	var blips, downs int
	if err := f.st.DB.QueryRow("SELECT count(*) FILTER (WHERE kind = 'blip'), count(*) FILTER (WHERE kind = 'down') FROM uptime_events WHERE check_id = ?", chk.ID).Scan(&blips, &downs); err != nil || blips != 1 || downs != 1 {
		t.Fatalf("events after the trim: %d blips, %d downs, %v; want 1 and 1", blips, downs, err)
	}
	if again, err := f.s.rollUp(f.ctx, now.Add(20*time.Second), end); err != nil || again != 0 {
		t.Fatalf("a second roll-up in the same minute: %d, %v", again, err)
	}
	// At 00:01:30 the last hour is rolled up too.
	if end, err := f.s.rollUp(f.ctx, now.Add(time.Minute), end); err != nil || end != day {
		t.Fatalf("rolled up to %d, %v; want %d", end, err, day)
	}
	if hours := rows(Hour); len(hours) != 2 || hours[day-3600] != [2]int64{1, 1} {
		t.Fatalf("hour rows at 00:01:30 = %v", hours)
	}
}

// fill gives web's environment a service named name with n checks, more
// than its own limit: only the organization's counts here.
func (f *fixture) fill(name string, n int) store.Service {
	f.t.Helper()
	svc, err := f.st.CreateService(f.ctx, store.CreateServiceParams{EnvironmentID: f.web.Env.ID, Name: name, Image: name, Port: 3000})
	if err != nil {
		f.t.Fatal(err)
	}
	p := createParams(defaultSettings())
	p.ServiceID, p.Url, p.CreatedAt, p.CreatedBy = &svc.ID, "https://"+name+".example.com/", now(), "test"
	err = f.st.Tx(f.ctx, func(q *store.Queries) error {
		for range n {
			if _, err := q.CreateUptimeCheck(f.ctx, p); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return svc
}

// An organization's limit counts the checks that run, not those of
// archived services. Checking domains with room for only some adds
// those, and Unchecked names the rest and the limit.
func TestOrganizationLimit(t *testing.T) {
	f := newFixture(t)
	archive := func(svc store.Service) {
		t.Helper()
		at := now()
		if err := f.st.ArchiveService(f.ctx, store.ArchiveServiceParams{ArchivedAt: &at, ID: svc.ID}); err != nil {
			t.Fatal(err)
		}
	}
	archive(f.fill("old", orgMaxChecks))
	other := f.fill("other", orgMaxChecks-2)
	at := now()
	for _, host := range []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com"} {
		if _, err := f.st.CreateDomain(f.ctx, store.CreateDomainParams{Hostname: host, ServiceID: f.web.Svc.ID, VerifiedAt: &at}); err != nil {
			t.Fatal(err)
		}
	}
	unchecked := func(hosts int, full string) {
		t.Helper()
		got, err := f.s.Unchecked(f.ctx, f.web)
		if err != nil || len(got.Hostnames) != hosts || !strings.Contains(got.Full, full) || (full == "") != (got.Full == "") {
			t.Fatalf("unchecked = %+v, %v; want %d domains, %q", got, err, hosts, full)
		}
	}

	unchecked(5, "")
	if added, err := f.s.CheckDomains(f.ctx, f.web, "test"); err != nil || len(added) != 2 {
		t.Fatalf("added %d checks, %v; want the 2 that fit", len(added), err)
	}
	unchecked(3, "at its limit of 100 uptime checks")
	if _, err := f.s.CheckDomains(f.ctx, f.web, "test"); err == nil || !strings.Contains(err.Error(), "at its limit of 100 uptime checks") {
		t.Fatalf("checking domains with no room = %v", err)
	}
	if _, err := f.s.AddOutside(f.ctx, 1, "test", apitypes.AddUptimeCheckRequest{URL: "https://vendor.example/"}); err == nil || !strings.Contains(err.Error(), "at its limit of 100 uptime checks") {
		t.Fatalf("an outside check with no room = %v", err)
	}

	archive(other)
	unchecked(3, "")
	f.fill("more", orgMaxChecks-3)
	if added, err := f.s.CheckDomains(f.ctx, f.web, "test"); err != nil || len(added) != 1 {
		t.Fatalf("added %d checks, %v; want the 1 that fits", len(added), err)
	}
}
