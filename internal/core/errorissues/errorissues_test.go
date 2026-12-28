package errorissues

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/alerts"
	"github.com/NordTempo/tempoDock/internal/store"
	"github.com/NordTempo/tempoDock/internal/store/storetest"
)

// healthHost deploys every release with the health check path /health.
type healthHost struct{}

func (healthHost) HealthPath(store.Release) string { return "/health" }

// alertHost is an alerts.Host that sends nothing.
type alertHost struct{}

func (alertHost) ProjectName(_ int64, name string) string                { return name }
func (alertHost) EnvironmentName(_ int64, name string) string            { return name }
func (alertHost) Muted(alerts.Signal) int64                              { return 0 }
func (alertHost) Publish(store.Alert)                                    {}
func (alertHost) Opened(context.Context, store.Alert)                    {}
func (alertHost) Resolved(context.Context, store.Alert)                  {}
func (alertHost) Notify(context.Context, store.Alert, string, time.Time) {}

// fixture is a Service on a fresh store with service shop/production/web
// running its release 1.
type fixture struct {
	t   testing.TB
	ctx context.Context
	st  *store.Store
	s   *Service
	web int64
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "dock.db"))
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	srv, err := st.CreateServer(ctx, store.CreateServerParams{Name: "cp", Local: true})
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
	f := &fixture{t: t, ctx: ctx, st: st, web: svc.ID}
	f.s = New(Deps{Store: st, Log: discard(), Host: healthHost{}, Alerts: alerts.New(alerts.Deps{Store: st, Log: discard(), Host: alertHost{}})})
	if err := st.ActivateRelease(ctx, store.ActivateReleaseParams{FinishedAt: new(time.Now()), ID: f.release(1).ID}); err != nil {
		t.Fatal(err)
	}
	return f
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// release adds release number of web, deploying.
func (f *fixture) release(number int64) store.Release {
	f.t.Helper()
	r, err := f.st.CreateRelease(f.ctx, store.CreateReleaseParams{ServiceID: f.web, Number: number, Source: "image", Config: []byte{}})
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// write writes what sink holds as a tick does.
func (f *fixture) write(sink *sink) []issueEvent {
	f.t.Helper()
	batch, _ := sink.take()
	events, err := f.s.write(f.ctx, batch, time.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return events
}

// titles are the titles of web's issues, sorted.
func (f *fixture) titles() []string {
	f.t.Helper()
	rows, err := f.st.ListServiceErrorIssues(f.ctx, store.ListServiceErrorIssuesParams{ServiceID: f.web, MaxRows: 100})
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Title)
	}
	slices.Sort(out)
	return out
}

// An issue is new for its first day, even in the release it started in;
// after that it is ongoing.
func TestState(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		age  time.Duration
		want apitypes.ErrorState
	}{
		{age: time.Hour, want: apitypes.ErrorNew},
		{age: 25 * time.Hour, want: apitypes.ErrorOngoing},
	} {
		r := Row{FirstRelease: 3, LastRelease: 3, FirstSeen: at.Add(-tc.age)}
		if got := state(r, at); got != tc.want {
			t.Errorf("%s old: %s, want %s", tc.age, got, tc.want)
		}
	}
}

// An issue spikes from the first hour of a run at 20 errors and 10
// times its usual rate, if it is a day old; the hour running may still
// be short of it.
func TestSpike(t *testing.T) {
	at := time.Date(2026, 12, 18, 14, 30, 0, 0, time.UTC)
	old := at.Add(-30 * 24 * time.Hour)
	_, before := UsualWindow(at)
	weekOf := func(perHour int64) int64 { from, _ := UsualWindow(at); return perHour * (before - from) / 3600 }
	hour := func(i int) *time.Time { h := time.Unix(trendStart(at)+int64(i)*3600, 0).UTC(); return &h }
	trend := func(tail ...int64) []int64 { return append(make([]int64, TrendHours-len(tail)), tail...) }
	for _, tc := range []struct {
		name  string
		trend []int64
		week  int64
		first time.Time
		want  *time.Time
	}{
		{"steady", trend(80, 90, 85), weekOf(84), old, nil},
		{"jump", trend(3, 96, 412), weekOf(3), old, hour(22)},
		{"hour running still low", trend(3, 96, 412, 5), weekOf(3), old, hour(21)},
		{"too few", trend(0, 19), 0, old, nil},
		{"new", trend(3, 96, 412), 0, at.Add(-3 * time.Hour), nil},
		{"two days old, quiet before", trend(0, 40), 0, at.Add(-48 * time.Hour), hour(23)},
	} {
		got := errorSpike(tc.trend, tc.week, tc.first, at)
		var since *time.Time
		if got != nil {
			since = &got.Since
		}
		if !reflect.DeepEqual(since, tc.want) {
			t.Errorf("%s: spike since %v, want %v", tc.name, since, tc.want)
		}
	}
}

// An expected error's issue is hidden from its first error, without an
// alert. It opens when many come at once, on its first day too, and as
// any other issue once a person resolved it or stopped ignoring it; quiet
// for a week and seen again, it is hidden again.
func TestExpectedErrors(t *testing.T) {
	noon := time.Now().Truncate(time.Hour).Add(-30 * 24 * time.Hour)
	tick := func(f *fixture, at time.Time, n int64) store.ErrorIssue {
		t.Helper()
		f.s.Add(f.web, "action", Error{Source: apitypes.ErrorFromLogs, Title: "Error: Failed to find Server Action.", Count: n, First: at, Last: at, Release: 1, Expected: true})
		f.s.Tick(f.ctx, at)
		i, err := f.st.GetErrorIssueByFingerprint(f.ctx, store.GetErrorIssueByFingerprintParams{ServiceID: f.web, Fingerprint: "action"})
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	alertKinds := func(f *fixture) []string {
		var out []string
		for _, a := range f.s.d.Alerts.Find(func(store.Alert) bool { return true }) {
			out = append(out, a.Kind)
		}
		return out
	}
	hidden := func(f *fixture, i store.ErrorIssue, when string) {
		t.Helper()
		if i.IgnoredAt == nil || !i.IgnoredUntilSpike || i.IgnoredBy != byDock || i.ResolvedAt == nil || len(alertKinds(f)) != 0 {
			t.Fatalf("%s: issue %+v, alerts %v; want it hidden until it spikes", when, i, alertKinds(f))
		}
	}

	f := newFixture(t)
	hidden(f, tick(f, noon, 3), "first seen")
	if n, err := f.s.NewInRelease(f.ctx, f.web, 1); err != nil || n != 0 {
		t.Fatalf("new in the release while hidden: %d, %v", n, err)
	}
	hidden(f, tick(f, noon.Add(time.Minute), 3), "seen again")
	if i := tick(f, noon.Add(2*time.Minute), 30); i.IgnoredAt != nil || i.ResolvedAt != nil || !slices.Equal(alertKinds(f), []string{string(apitypes.AlertErrorSpike)}) {
		t.Fatalf("many at once: issue %+v, alerts %v; want it open with a spike alert", i, alertKinds(f))
	}

	f = newFixture(t)
	if i := tick(f, noon, 30); i.IgnoredAt != nil || i.ResolvedAt != nil {
		t.Fatalf("many in the first minute: %+v, want it open", i)
	}
	for m := time.Minute; m <= 65*time.Minute; m += time.Minute {
		tick(f, noon.Add(m), 30)
		if !slices.Equal(alertKinds(f), []string{string(apitypes.AlertErrorSpike)}) {
			t.Fatalf("%s into the spike: alerts %v, want the spike's", m, alertKinds(f))
		}
	}
	f.s.Tick(f.ctx, noon.Add(4*time.Hour))
	if kinds := alertKinds(f); len(kinds) != 0 {
		t.Fatalf("after the spike: alerts %v", kinds)
	}
	if n, err := f.s.NewInRelease(f.ctx, f.web, 1); err != nil || n != 1 {
		t.Fatalf("new in the release once it is open: %d, %v", n, err)
	}
	later := noon.Add(8 * 24 * time.Hour)
	if _, _, err := f.s.Retain(f.ctx, later); err != nil {
		t.Fatal(err)
	}
	f.s.Tick(f.ctx, later)
	again := tick(f, later.Add(time.Minute), 1)
	hidden(f, again, "after a quiet week")
	if _, err := f.st.UnignoreErrorIssue(f.ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	if i := tick(f, later.Add(2*time.Minute), 1); i.IgnoredAt != nil || i.RegressedAt == nil {
		t.Fatalf("a person stopped ignoring it after a quiet week: %+v, want it back as any other", i)
	}

	// With as many alerts open as a service may have it still opens.
	f = newFixture(t)
	for n := range alertsPerService {
		f.s.d.Alerts.Raise(f.ctx, alerts.Signal{Severity: apitypes.SeverityWarning, Kind: apitypes.AlertNewError, Title: "another", Key: alertKey + strconv.FormatInt(f.web, 10) + ":new:" + strconv.Itoa(900+n), ServiceID: f.web}, noon)
	}
	if i := tick(f, noon, 30); i.IgnoredAt != nil || i.ResolvedAt != nil || len(alertKinds(f)) != alertsPerService {
		t.Fatalf("many at once with the alerts full: %+v, alerts %v", i, alertKinds(f))
	}

	for name, change := range map[string]func(id int64) error{
		"stopped ignoring": func(id int64) error { _, err := f.st.UnignoreErrorIssue(f.ctx, id); return err },
		"resolved": func(id int64) error {
			if err := f.st.ReopenErrorIssue(f.ctx, id); err != nil {
				return err
			}
			_, err := f.st.ResolveErrorIssue(f.ctx, store.ResolveErrorIssueParams{ResolvedAt: &noon, ResolvedBy: "ada", ID: id})
			return err
		},
	} {
		f = newFixture(t)
		if err := change(tick(f, noon, 3).ID); err != nil {
			t.Fatal(err)
		}
		if i := tick(f, noon.Add(time.Minute), 1); i.IgnoredAt != nil || i.RegressedAt == nil {
			t.Errorf("%s by a person: %+v, want it back as any other", name, i)
		}
	}
}

// A flood of distinct errors is bounded: the sink keeps 50 fingerprints
// per service, a tick opens 10 issues per service, and a service has at
// most three error alerts open.
func TestFloodIsBounded(t *testing.T) {
	f := newFixture(t)
	var sink sink
	at := time.Now()
	for i := range 80 {
		title := "error " + strconv.Itoa(i)
		sink.add(f.web, "fp-"+title, Error{Source: apitypes.ErrorFromLogs, Title: title, Count: 1, First: at, Last: at, Release: 1})
	}
	batch, dropped := sink.take()
	if len(batch) != maxPendingPerService || dropped != 80-maxPendingPerService {
		t.Fatalf("pending = %d, dropped %d; want %d and %d", len(batch), dropped, maxPendingPerService, 80-maxPendingPerService)
	}
	events, err := f.s.write(f.ctx, batch, at)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		f.s.issueAlert(f.ctx, e, at)
	}
	if n := len(f.titles()); n != maxNewIssues {
		t.Fatalf("%d issues, want %d", n, maxNewIssues)
	}
	prefix := alertKey + strconv.FormatInt(f.web, 10) + ":"
	open := f.s.d.Alerts.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, prefix) })
	if len(open) != alertsPerService {
		t.Fatalf("%d error alerts open, want %d", len(open), alertsPerService)
	}
}

// A release that fails its health check opens an issue for what its app
// really logged, and none for the noise of the failed deploy: the app's
// lines about Dock's probe getting a 404, and what it first wrote while
// Dock stopped it. While it deploys its errors wait in the sink. The
// probe's line in the release that is live is an issue.
func TestFailedReleaseErrorsKeepTheRealOnes(t *testing.T) {
	f := newFixture(t)
	rel := f.release(2)
	at := time.Now()
	logged := func(title string, when time.Time) Error {
		return Error{Source: apitypes.ErrorFromLogs, Title: title, Count: 3, First: when, Last: when, Release: 2}
	}
	stop := at.Add(10 * time.Second)

	// Batches come from a sink of the test's own; only held errors go
	// back into the service's.
	var own sink
	own.add(f.web, "fp-probe", logged(`error: GET /health 404`, at))
	own.add(f.web, "fp-crash", logged(`panic: no DATABASE_URL`, at))
	own.add(f.web, "fp-other", logged(`error: GET /healthz 404 not found`, at))
	own.add(f.web, "fp-shutdown", logged(`error: connection closed during shutdown`, stop.Add(time.Second)))
	if events := f.write(&own); len(events) != 0 || len(f.titles()) != 0 {
		t.Fatalf("while release 2 deploys: %d alerts, issues %q; want none", len(events), f.titles())
	}
	f.s.Stopped(f.web, 2, stop)
	if err := f.st.FailRelease(f.ctx, store.FailReleaseParams{Error: "health check failed", ErrorCode: string(apitypes.CodeHealthCheckFailed), FinishedAt: new(at), ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	want := []string{`error: GET /healthz 404 not found`, `panic: no DATABASE_URL`}
	if events := f.write(&f.s.sink); len(events) != 2 || !slices.Equal(f.titles(), want) {
		t.Fatalf("after release 2 failed: %d alerts, issues %q; want 2 and %q", len(events), f.titles(), want)
	}
	if batch, _ := f.s.sink.take(); len(batch) != 0 {
		t.Fatalf("a failed release's errors stay in the sink: %d", len(batch))
	}

	probe := logged(`error: GET /health 404`, at)
	probe.Release = 1
	own.add(f.web, "fp-probe", probe)
	if events := f.write(&own); len(events) != 1 || len(f.titles()) != 3 {
		t.Fatalf("in the live release: %d alerts, issues %q; want 1 alert and 3 issues", len(events), f.titles())
	}
}

// A service has at most maxServiceIssues issues, however many new ones a
// tick brings.
func TestServiceIssuesCapped(t *testing.T) {
	f := newFixture(t)
	at := time.Now()
	for i := range maxServiceIssues - 2 {
		if _, err := f.st.CreateErrorIssue(f.ctx, store.CreateErrorIssueParams{
			OrgID: 1, ProjectID: 1, EnvironmentID: 1, ServiceID: f.web, Fingerprint: "old-" + strconv.Itoa(i),
			Source: string(apitypes.ErrorFromLogs), Title: "old", Count: 1, FirstSeen: at, LastSeen: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var own sink
	for i := range 5 {
		title := "new " + strconv.Itoa(i)
		own.add(f.web, "fp-"+title, Error{Source: apitypes.ErrorFromLogs, Title: title, Count: 1, First: at, Last: at, Release: 1})
	}
	f.write(&own)
	if n, err := f.st.CountServiceErrorIssues(f.ctx, f.web); err != nil || n != maxServiceIssues {
		t.Fatalf("%d issues, %v; want %d", n, err, maxServiceIssues)
	}
}

// Marks says of every issue what List says, reading trends only for the
// busy ones: its state, whether it changed and its spike.
func TestMarksMatchList(t *testing.T) {
	f := newFixture(t)
	at := now()
	hour := at.Truncate(time.Hour).Unix()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.st.DB.ExecContext(f.ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	ago := func(h int) time.Time { return at.Add(-time.Duration(h) * time.Hour) }
	for n := range 60 {
		i, err := f.st.CreateErrorIssue(f.ctx, store.CreateErrorIssueParams{
			OrgID: 1, ProjectID: 1, EnvironmentID: 1, ServiceID: f.web, Fingerprint: strconv.Itoa(n), Source: "logs",
			Title: strconv.Itoa(n), Count: 1, FirstSeen: ago(12 + n%3*40), LastSeen: ago(n % 30),
		})
		if err != nil {
			t.Fatal(err)
		}
		switch n % 5 {
		case 1:
			exec("UPDATE error_issues SET regressed_at = ? WHERE id = ?", ago(n%40), i.ID)
		case 2:
			exec("UPDATE error_issues SET resolved_at = ? WHERE id = ?", at, i.ID)
		}
		for h, count := range []int64{int64(n%4) * 30, int64(n%2) * 90, 2, 1} {
			if err := f.st.AddErrorCount(f.ctx, store.AddErrorCountParams{IssueID: i.ID, Hour: hour - int64(h)*3600, Count: count}); err != nil {
				t.Fatal(err)
			}
		}
	}
	all := func(int64, int64) bool { return true }
	seen := Seen{At: new(ago(5)), Since: ago(5), spiking: map[int64]bool{4: true, 10: true}, lastIssue: 50}
	for name, q := range map[string]ListQuery{
		"no since":       {},
		"since a day":    {Since: ago(24)},
		"since you look": {Since: seen.Since, Seen: seen},
	} {
		rows, err := f.st.ListOrgErrorIssues(f.ctx, store.ListOrgErrorIssuesParams{OrgID: 1, HiddenEnvironments: "[]", MaxRows: 60})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			q.Rows = append(q.Rows, Row(r))
		}
		q.Org, q.Limit, q.Reads, q.Sees = 1, 55, all, all
		type mark struct {
			state   apitypes.ErrorState
			changed bool
			spike   apitypes.ErrorSpike
		}
		marks := func(issues []apitypes.ErrorIssue) (map[int64]mark, int) {
			out, spikes := map[int64]mark{}, 0
			for _, i := range issues {
				m := mark{state: i.State, changed: i.Changed}
				if i.Spike != nil {
					m.spike = *i.Spike
					spikes++
				}
				out[i.ID] = m
			}
			return out, spikes
		}
		list, err := f.s.List(f.ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.s.Marks(f.ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		want, spikes := marks(list.Issues)
		if spikes == 0 || len(want) != 55 {
			t.Fatalf("%s: %d issues with %d spikes, want 55 and some", name, len(want), spikes)
		}
		if have, _ := marks(got); !reflect.DeepEqual(have, want) {
			t.Errorf("%s: marks %v, want the list's %v", name, have, want)
		}
		q.NoFacets = true
		plain, err := f.s.List(f.ctx, q)
		if err != nil || plain.Facets != nil || len(list.Facets) != 1 || !reflect.DeepEqual(plain.Issues, list.Issues) {
			t.Errorf("%s: without facets the list has %v, %v; want its issues alone", name, plain.Facets, err)
		}
	}
}
