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
