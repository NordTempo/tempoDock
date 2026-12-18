package core

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/sitewatch"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// errorsFor ticks the error sink into the store until the list for f
// holds n issues, and returns it. Followers read lines on their own
// goroutines, so it waits for them, ending errors that wait for a line
// as the tick does after errorQuiet.
func (h *harness) errorsFor(f ErrorFilter, n int) apitypes.ErrorList {
	h.t.Helper()
	var list apitypes.ErrorList
	eventually(h.t, fmt.Sprintf("%d error issues", n), func() bool {
		h.c.errorsTick(h.ctx, time.Now().Add(errorQuiet))
		var err error
		list, err = h.c.ListErrors(h.ctx, testSystem, f)
		if err != nil {
			h.t.Fatal(err)
		}
		return len(list.Issues) == n
	})
	return list
}

// followedNow waits until a service release's container is followed.
func (h *harness) followedNow(ref ServiceRef, number int64) {
	h.t.Helper()
	id := h.containerID(ref, number)
	eventually(h.t, "the container to be followed", func() bool { return h.followed(id) })
}

// A running container's errors become issues of its service: a stack
// trace is one issue, the same error again counts on it, info lines
// (Caddy's JSON access log among them) are no errors, secret values are
// masked, and a new issue alerts.
func TestLogErrorsBecomeIssues(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.set(web.Env(), "web", map[string]string{"STRIPE_KEY": "sk_live_51abcdef"}, false)
	h.deploy(web, "app:1")
	h.followedNow(web, 1)

	h.rt.AddStderr(h.ctr(web, 1),
		`{"level":"info","ts":1730980800.5,"logger":"http.log.access","msg":"handled request","status":200}`,
		`{"level":"error","msg":"charge 4411 failed with sk_live_51abcdef"}`,
		"panic: runtime error: index out of range [3] with length 2",
		"",
		"goroutine 1 [running]:",
		"main.total(...)",
		"\t/app/cart.go:42 +0x1d",
		"listening on :8080",
		`{"level":"error","msg":"charge 9 failed with sk_live_51abcdef"}`,
	)
	// Tick on the real clock first: a forced quiet tick (errorsFor) would
	// end the panic before the follower has read its whole stack trace.
	// The panic is stored once the line after it was read.
	eventually(t, "the panic and the first charge stored", func() bool {
		h.c.errorsTick(h.ctx, time.Now())
		l, err := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{})
		if err != nil {
			t.Fatal(err)
		}
		return len(l.Facets) == 1 && l.Facets[0].Events >= 2
	})
	// Then wait for the last charge line too: 3 events in all.
	var list apitypes.ErrorList
	eventually(t, "all three error lines counted", func() bool {
		list = h.errorsFor(ErrorFilter{}, 2)
		return len(list.Facets) == 1 && list.Facets[0].Events == 3
	})
	byTitle := map[string]apitypes.ErrorIssue{}
	for _, i := range list.Issues {
		byTitle[i.Title] = i
	}
	charge := byTitle["charge 9 failed with "+secretMask]
	panicked := byTitle["panic: runtime error: index out of range [3] with length 2"]
	if charge.Count != 2 || charge.Source != apitypes.ErrorFromLogs || charge.State != apitypes.ErrorNew || charge.FirstRelease != 1 || charge.Service != "web" {
		t.Fatalf("charge issue = %+v (issues %+v)", charge, list.Issues)
	}
	if panicked.Count != 1 || panicked.Culprit != "main.total (/app/cart.go:42)" {
		t.Fatalf("panic issue = %+v", panicked)
	}
	if got := charge.Trend[len(charge.Trend)-1]; len(charge.Trend) != errorTrendHours || got != 2 {
		t.Fatalf("trend = %v, want 2 in its last hour", charge.Trend)
	}
	if len(list.Facets) != 1 || list.Facets[0] != (apitypes.ErrorFacet{Project: "shop", Environment: "production", Service: "web", Issues: 2, New: 2, Events: 3}) {
		t.Fatalf("facets = %+v", list.Facets)
	}
	d, err := h.c.GetError(h.ctx, testSystem, panicked.ID)
	if err != nil || !strings.Contains(d.Sample, "goroutine 1 [running]:") || strings.Contains(d.Sample, "listening") {
		t.Fatalf("panic detail = %+v, %v", d, err)
	}
	if d, _ := h.c.GetError(h.ctx, testSystem, charge.ID); strings.Contains(d.Sample, "sk_live") {
		t.Fatalf("a secret in the sample: %q", d.Sample)
	}

	key := "errors:" + itoa(h.serviceID(web)) + ":new:" + itoa(charge.ID)
	a := h.openAlert(key, true)
	if a.Kind != string(apitypes.AlertNewError) || !strings.Contains(a.Target, `"error_issue":`+itoa(charge.ID)) || a.ProjectID == nil || a.ServiceID == nil {
		t.Fatalf("alert = %+v", a)
	}
	if rel, err := h.c.GetRelease(h.ctx, testSystem, web, 1); err != nil || rel.NewErrors != 2 {
		t.Fatalf("release 1 new errors = %d, %v; want 2", rel.NewErrors, err)
	}
	// A day on, the alert resolves itself.
	h.c.expireErrorAlerts(h.ctx, time.Now().Add(errorNewFor+time.Minute))
	h.openAlert(key, false)
}

// sinkError puts one log error of a service into the sink, as a
// follower would.
func (h *harness) sinkError(ref ServiceRef, title string, at time.Time) {
	h.c.issues.add(h.serviceID(ref), "fp-"+title, pendingError{source: apitypes.ErrorFromLogs, title: title, count: 1, first: at, last: at, release: 1})
}

// A resolved issue leaves the open list; seen again, it regresses and
// alerts. Seven quiet days resolve an issue by itself, and a resolved
// one goes after 30 more.
func TestErrorResolveAndRegress(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	h.sinkError(web, "db down", time.Now())
	issue := h.errorsFor(ErrorFilter{}, 1).Issues[0]

	dev := h.in(h.member("dev@x", map[string]apitypes.Scope{"test": apitypes.ScopeDeploy}), "test")
	got, err := h.c.ResolveError(h.ctx, dev, issue.ID)
	if err != nil || got.State != apitypes.ErrorResolved || got.ResolvedBy != dev.Name || got.ResolvedAt == nil {
		t.Fatalf("resolved = %+v, %v", got, err)
	}
	h.openAlert("errors:"+itoa(h.serviceID(web))+":new:"+itoa(issue.ID), false)
	if open, _ := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{}); len(open.Issues) != 0 || len(open.Facets) != 0 {
		t.Fatalf("open after resolving = %+v", open)
	}
	if res, _ := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{State: "resolved"}); len(res.Issues) != 1 {
		t.Fatalf("resolved list = %+v", res)
	}
	events, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "error.resolve", Limit: 5})
	if err != nil || len(events) != 1 || events[0].Actor != dev.Name {
		t.Fatalf("audit = %+v, %v", events, err)
	}

	// It comes back in other words (its numbers changed): the alert says
	// those.
	at := time.Now()
	h.c.issues.add(h.serviceID(web), "fp-db down", pendingError{source: apitypes.ErrorFromLogs, title: "db down on shard 2", count: 1, first: at, last: at, release: 1})
	back := h.errorsFor(ErrorFilter{}, 1).Issues[0]
	if back.ID != issue.ID || back.State != apitypes.ErrorRegressed || back.Count != 2 || back.ResolvedAt != nil {
		t.Fatalf("regressed = %+v", back)
	}
	if a := h.openAlert("errors:"+itoa(h.serviceID(web))+":regressed:"+itoa(issue.ID), true); a.Kind != string(apitypes.AlertErrorRegressed) || !strings.HasSuffix(a.Title, ": db down on shard 2") {
		t.Fatalf("regression alert = %+v", a)
	}

	if _, _, err := h.c.retainErrors(h.ctx, time.Now().Add(errorQuietFor+time.Hour)); err != nil {
		t.Fatal(err)
	}
	quiet, err := h.c.GetError(h.ctx, testSystem, issue.ID)
	if err != nil || quiet.State != apitypes.ErrorResolved || quiet.ResolvedBy != "" {
		t.Fatalf("after 7 quiet days = %+v, %v", quiet.ErrorIssue, err)
	}
	if _, _, err := h.c.retainErrors(h.ctx, time.Now().Add(errorKeepFor+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.GetError(h.ctx, testSystem, issue.ID); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("after 30 more days: %v, want not found", err)
	}
}

// An ignored issue leaves the open list with its alerts; seen again, it
// counts but stays ignored without alerting, and it outlives retention.
// Stopping ignoring leaves it resolved, so the next error regresses it.
func TestErrorIgnore(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	h.sinkError(web, "bad ref", time.Now())
	issue := h.errorsFor(ErrorFilter{}, 1).Issues[0]
	newKey := "errors:" + itoa(h.serviceID(web)) + ":new:" + itoa(issue.ID)
	h.openAlert(newKey, true)

	dev := h.in(h.member("dev@x", map[string]apitypes.Scope{"test": apitypes.ScopeDeploy}), "test")
	got, err := h.c.IgnoreError(h.ctx, dev, issue.ID, apitypes.IgnoreErrorRequest{})
	if err != nil || got.State != apitypes.ErrorIgnored || got.IgnoredBy != dev.Name || got.ResolvedAt == nil {
		t.Fatalf("ignored = %+v, %v", got, err)
	}
	h.openAlert(newKey, false)
	if open, _ := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{}); len(open.Issues) != 0 || len(open.Facets) != 0 {
		t.Fatalf("open after ignoring = %+v", open)
	}

	h.sinkError(web, "bad ref", time.Now())
	eventually(t, "the ignored issue counted", func() bool {
		h.c.errorsTick(h.ctx, time.Now().Add(errorQuiet))
		i, err := h.c.GetError(h.ctx, testSystem, issue.ID)
		return err == nil && i.Count == 2
	})
	if i, _ := h.c.GetError(h.ctx, testSystem, issue.ID); i.State != apitypes.ErrorIgnored {
		t.Fatalf("seen again = %+v", i.ErrorIssue)
	}
	h.openAlert("errors:"+itoa(h.serviceID(web))+":regressed:"+itoa(issue.ID), false)

	if _, _, err := h.c.retainErrors(h.ctx, time.Now().Add(errorKeepFor+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if i, err := h.c.GetError(h.ctx, testSystem, issue.ID); err != nil || i.State != apitypes.ErrorIgnored {
		t.Fatalf("after retention = %+v, %v", i.ErrorIssue, err)
	}

	if got, err = h.c.UnignoreError(h.ctx, dev, issue.ID); err != nil || got.State != apitypes.ErrorResolved {
		t.Fatalf("unignored = %+v, %v", got, err)
	}
	h.sinkError(web, "bad ref", time.Now())
	if back := h.errorsFor(ErrorFilter{}, 1).Issues[0]; back.State != apitypes.ErrorRegressed {
		t.Fatalf("seen after unignoring = %+v", back)
	}
	for _, action := range []string{"error.ignore", "error.unignore"} {
		if events, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: action, Limit: 5}); err != nil || len(events) != 1 {
			t.Fatalf("audit %s = %+v, %v", action, events, err)
		}
	}
}

// An issue is new for its first day, even in the release it started in;
// after that it is ongoing.
func TestErrorState(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		age  time.Duration
		want apitypes.ErrorState
	}{
		{age: time.Hour, want: apitypes.ErrorNew},
		{age: 25 * time.Hour, want: apitypes.ErrorOngoing},
	} {
		r := issueRow{FirstRelease: 3, LastRelease: 3, FirstSeen: at.Add(-tc.age)}
		if got := errorState(r, at); got != tc.want {
			t.Errorf("%s old: %s, want %s", tc.age, got, tc.want)
		}
	}
}

// An issue spikes from the first hour of a run at 20 errors and 10
// times its usual rate, if it is a day old; the hour running may still
// be short of it.
func TestErrorSpike(t *testing.T) {
	at := time.Date(2026, 12, 18, 14, 30, 0, 0, time.UTC)
	old := at.Add(-30 * 24 * time.Hour)
	_, before := usualWindow(at)
	weekOf := func(perHour int64) int64 { from, _ := usualWindow(at); return perHour * (before - from) / 3600 }
	hour := func(i int) *time.Time { h := time.Unix(trendStart(at)+int64(i)*3600, 0).UTC(); return &h }
	trend := func(tail ...int64) []int64 { return append(make([]int64, errorTrendHours-len(tail)), tail...) }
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

// An issue's usual rate comes from the week before its last two hours,
// over the hours since it was first seen; the list and the issue flag
// the spike in the hour running while the issue is open and not
// regressed.
func TestErrorUsualAndSpike(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	h.sinkError(web, "context deadline exceeded", time.Now())
	h.sinkError(web, "connection reset by peer", time.Now())
	issues := h.errorsFor(ErrorFilter{}, 2).Issues
	_, before := usualWindow(time.Now())
	running := before + 3600
	for _, i := range issues {
		h.exec("UPDATE error_issues SET first_seen = ? WHERE id = ?", time.Now().Add(-4*24*time.Hour).UTC(), i.ID)
		for hr := before - 4*24*3600; hr < before; hr += 3600 {
			if err := h.c.store.AddErrorCount(h.ctx, store.AddErrorCountParams{IssueID: i.ID, Hour: hr, Count: 3}); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.c.store.AddErrorCount(h.ctx, store.AddErrorCountParams{IssueID: i.ID, Hour: running, Count: 412}); err != nil {
			t.Fatal(err)
		}
	}
	spiking := func(s *apitypes.ErrorSpike) bool {
		return s != nil && s.Usual >= 2.9 && s.Usual <= 3.1 && s.Since.Unix() == running
	}
	got, err := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range got.Issues {
		if !spiking(i.Spike) {
			t.Fatalf("%s: spike %+v; want usual about 3 since %v", i.Title, i.Spike, time.Unix(running, 0).UTC())
		}
	}
	d, err := h.c.GetError(h.ctx, testSystem, issues[0].ID)
	if err != nil || !spiking(d.Spike) {
		t.Fatalf("detail spike %+v, %v; want the list's", d.Spike, err)
	}
	ignored, err := h.c.IgnoreError(h.ctx, testSystem, issues[0].ID, apitypes.IgnoreErrorRequest{})
	if err != nil || ignored.Spike != nil {
		t.Fatalf("ignored spike %+v, %v; want none", ignored.Spike, err)
	}
}

// An ongoing issue that begins to spike raises an alert about it, once
// while the spike runs, which stays while the last full hour spikes and
// resolves when the spike ends.
func TestIssueSpikeAlert(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	h.sinkError(web, "pool timeout", time.Now())
	issue := h.errorsFor(ErrorFilter{}, 1).Issues[0]
	h.exec("UPDATE error_issues SET first_seen = ? WHERE id = ?", time.Now().Add(-4*24*time.Hour).UTC(), issue.ID)
	_, before := usualWindow(time.Now())
	for hr := before - 4*24*3600; hr < before; hr += 3600 {
		if err := h.c.store.AddErrorCount(h.ctx, store.AddErrorCountParams{IssueID: issue.ID, Hour: hr, Count: 3}); err != nil {
			t.Fatal(err)
		}
	}
	key := "errors:" + itoa(h.serviceID(web)) + ":spike:" + itoa(issue.ID)
	burst := func() {
		h.c.issues.add(h.serviceID(web), "fp-pool timeout", pendingError{source: apitypes.ErrorFromLogs, title: "pool timeout", count: 40, first: time.Now(), last: time.Now(), release: 1})
		h.c.errorsTick(h.ctx, time.Now())
	}
	burst()
	a := h.openAlert(key, true)
	if a.Kind != string(apitypes.AlertErrorSpike) || !strings.Contains(a.Target, `"error_issue":`+itoa(issue.ID)) || !strings.Contains(a.Message, "about 3 an hour") {
		t.Fatalf("alert = %+v", a)
	}
	burst()
	if b := h.openAlert(key, true); b.ID != a.ID || b.UpdatedAt != a.UpdatedAt {
		t.Fatalf("the spike going on changed its alert: %+v, was %+v", b, a)
	}
	h.c.endSpikeAlerts(h.ctx, time.Now().Add(time.Hour))
	h.openAlert(key, true)
	h.c.endSpikeAlerts(h.ctx, time.Now().Add(3*time.Hour))
	h.openAlert(key, false)
}

// An issue ignored for a while comes back when the time passes or its
// count reaches the mark: seen then, it regresses and alerts. Ignored
// until it spikes, it comes back with the spike alert of a spike that
// began after it was ignored.
func TestErrorIgnoreEnds(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	h.sinkError(web, "pool timeout", time.Now())
	issue := h.errorsFor(ErrorFilter{}, 1).Issues[0]
	h.exec("UPDATE error_issues SET first_seen = ? WHERE id = ?", time.Now().Add(-4*24*time.Hour).UTC(), issue.ID)
	svc := itoa(h.serviceID(web))
	regressed := "errors:" + svc + ":regressed:" + itoa(issue.ID)
	seen := func(want apitypes.ErrorState) {
		t.Helper()
		h.sinkError(web, "pool timeout", time.Now())
		h.c.errorsTick(h.ctx, time.Now().Add(errorQuiet))
		if i, err := h.c.GetError(h.ctx, testSystem, issue.ID); err != nil || i.State != want {
			t.Fatalf("seen = %+v, %v; want %s", i.ErrorIssue, err, want)
		}
	}
	if _, err := h.c.IgnoreError(h.ctx, testSystem, issue.ID, apitypes.IgnoreErrorRequest{Until: new(time.Now().Add(-time.Minute))}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("ignoring until a past time: %v", err)
	}

	got, err := h.c.IgnoreError(h.ctx, testSystem, issue.ID, apitypes.IgnoreErrorRequest{More: 2})
	if err != nil || got.IgnoredUntilCount != issue.Count+2 {
		t.Fatalf("ignored for 2 more = %+v, %v", got, err)
	}
	seen(apitypes.ErrorIgnored)
	seen(apitypes.ErrorRegressed)
	if a := h.openAlert(regressed, true); !strings.Contains(a.Message, "ignored for a while") {
		t.Fatalf("alert = %+v", a)
	}

	if _, err := h.c.IgnoreError(h.ctx, testSystem, issue.ID, apitypes.IgnoreErrorRequest{Until: new(time.Now().Add(time.Hour))}); err != nil {
		t.Fatal(err)
	}
	h.openAlert(regressed, false)
	seen(apitypes.ErrorIgnored)
	h.exec("UPDATE error_issues SET ignored_until = ? WHERE id = ?", time.Now().Add(-time.Second).UTC(), issue.ID)
	seen(apitypes.ErrorRegressed)
	h.openAlert(regressed, true)

	if _, err := h.c.IgnoreError(h.ctx, testSystem, issue.ID, apitypes.IgnoreErrorRequest{Spike: true}); err != nil {
		t.Fatal(err)
	}
	seen(apitypes.ErrorIgnored)
	h.openAlert(regressed, false)
	_, before := usualWindow(time.Now())
	for hr := before - 3*24*3600; hr < before; hr += 3600 {
		if err := h.c.store.AddErrorCount(h.ctx, store.AddErrorCountParams{IssueID: issue.ID, Hour: hr, Count: 3}); err != nil {
			t.Fatal(err)
		}
	}
	spike := "errors:" + svc + ":spike:" + itoa(issue.ID)
	burst := func(n int64) {
		h.c.issues.add(h.serviceID(web), "fp-pool timeout", pendingError{source: apitypes.ErrorFromLogs, title: "pool timeout", count: n, first: time.Now(), last: time.Now(), release: 1})
		h.c.errorsTick(h.ctx, time.Now())
	}
	burst(40)
	if i, err := h.c.GetError(h.ctx, testSystem, issue.ID); err != nil || i.State != apitypes.ErrorIgnored {
		t.Fatalf("a spike that began before the ignore ended it: %+v, %v", i.ErrorIssue, err)
	}
	h.openAlert(spike, false)

	h.exec("UPDATE error_issues SET ignored_at = ? WHERE id = ?", time.Now().Add(-2*time.Hour).UTC(), issue.ID)
	burst(1)
	h.openAlert(spike, true)
	if i, err := h.c.GetError(h.ctx, testSystem, issue.ID); err != nil || i.State != apitypes.ErrorOngoing || i.IgnoredAt != nil {
		t.Fatalf("after the spike = %+v, %v", i.ErrorIssue, err)
	}
}

// Retention keeps an issue ignored for good or until it spikes, and lets
// one go whose time ignore has passed.
func TestErrorIgnoreRetention(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	ignores := map[string]apitypes.IgnoreErrorRequest{
		"for good":    {},
		"until spike": {Spike: true},
		"until time":  {Until: new(time.Now().Add(time.Hour))},
	}
	ids := map[string]int64{}
	for title, req := range ignores {
		h.sinkError(web, title, time.Now())
		ids[title] = h.errorsFor(ErrorFilter{}, 1).Issues[0].ID
		if _, err := h.c.IgnoreError(h.ctx, testSystem, ids[title], req); err != nil {
			t.Fatal(err)
		}
	}
	h.exec("UPDATE error_issues SET ignored_until = ? WHERE id = ?", time.Now().Add(-time.Minute).UTC(), ids["until time"])
	if _, _, err := h.c.retainErrors(h.ctx, time.Now().Add(errorKeepFor+time.Hour)); err != nil {
		t.Fatal(err)
	}
	for title, id := range ids {
		_, err := h.c.GetError(h.ctx, testSystem, id)
		if gone := CodeOf(err) == apitypes.CodeNotFound; gone != (title == "until time") {
			t.Fatalf("%s: after retention %v", title, err)
		}
	}
}

// Another org's members don't see or resolve an org's issues; reading
// takes read and resolving deploy; a token limited to another
// environment sees none.
func TestErrorPermissions(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	h.sinkError(web, "boom", time.Now())
	issue := h.errorsFor(ErrorFilter{}, 1).Issues[0]

	stranger := h.in(h.member("bob@x", map[string]apitypes.Scope{"acme": apitypes.ScopeAdmin}), "acme")
	if list, err := h.c.ListErrors(h.ctx, stranger, ErrorFilter{}); err != nil || len(list.Issues) != 0 || len(list.Facets) != 0 {
		t.Fatalf("another org's list = %+v, %v", list, err)
	}
	if _, err := h.c.GetError(h.ctx, stranger, issue.ID); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("another org's admin read the issue: %v", err)
	}
	if _, err := h.c.ResolveError(h.ctx, stranger, issue.ID); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("another org's admin resolved the issue: %v", err)
	}

	reader := h.in(h.member("ro@x", map[string]apitypes.Scope{"test": apitypes.ScopeRead}), "test")
	if list, err := h.c.ListErrors(h.ctx, reader, ErrorFilter{Project: "shop", Environment: "production", Service: "web"}); err != nil || len(list.Issues) != 1 {
		t.Fatalf("a reader's list = %+v, %v", list, err)
	}
	if _, err := h.c.GetError(h.ctx, reader, issue.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.ResolveError(h.ctx, reader, issue.ID); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a reader resolved the issue: %v", err)
	}

	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	staging := testSystem
	staging.Kind, staging.Scope = "token", apitypes.ScopeDeploy
	es, err := h.c.envFor(h.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.ScopeRead, "testing")
	if err != nil {
		t.Fatal(err)
	}
	staging.ProjectID, staging.EnvironmentID, staging.ProjectName, staging.EnvironmentName = es.project.ID, es.env.ID, "shop", "staging"
	if list, err := h.c.ListErrors(h.ctx, staging, ErrorFilter{}); err != nil || len(list.Issues) != 0 || len(list.Facets) != 0 {
		t.Fatalf("a staging token's list = %+v, %v", list, err)
	}
	if _, err := h.c.GetError(h.ctx, staging, issue.ID); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("a staging token read production's issue: %v", err)
	}
}

// 5xx spikes are traffic issues; a few 5xx among many answers aren't.
// Browser errors become frontend issues under the store's group, only
// from the server the service runs on, without a second new-error alert.
func TestTrafficAndFrontendErrors(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	api := h.service("api", apitypes.CreateServiceRequest{})
	rel := h.deploy(web, "app:1")
	h.deploy(api, "app:1")
	at := time.Now().Truncate(time.Minute).Unix()
	h.c.trafficErrors(map[int64]*serviceTraffic{
		h.serviceID(web): {counts: node.HostTraffic{Requests: 100, Status: [4]uint64{90, 0, 0, 10}}},
		h.serviceID(api): {counts: node.HostTraffic{Requests: 1000, Status: [4]uint64{990, 0, 0, 10}}},
	}, at)
	traffic := h.errorsFor(ErrorFilter{Project: "shop", Environment: "production", Service: "web"}, 1).Issues[0]
	if traffic.Source != apitypes.ErrorFromTraffic || traffic.Title != "5xx answers" || traffic.Count != 10 || traffic.FirstRelease != 1 {
		t.Fatalf("traffic issue = %+v", traffic)
	}
	if list, _ := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{Project: "shop", Environment: "production", Service: "api"}); len(list.Issues) != 0 {
		t.Fatalf("api's 1%% 5xx made issues: %+v", list.Issues)
	}

	line := func(group uint64) string {
		return `{"t":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `,"s":1,"sv":` + itoa(h.serviceID(web)) + `,"rl":` + itoa(rel.ID) +
			`,"h":"web.apps.test","k":4,"n":"x is undefined","p":"/cart","v":1,"er":{"ty":"TypeError","st":"TypeError: x is undefined\n    at total (/assets/cart.js:1:2)","fr":"total (/assets/cart.js)","g":` +
			strconv.FormatUint(group, 10) + `}}`
	}
	batch := line(255) + "\n" + `{"t":1,"s":1,"sv":1,"k":1,"p":"/"}` + "\n" + line(255) + "\n"
	h.c.frontendErrors(h.c.localID, []byte(batch))
	h.c.frontendErrors(h.c.localID+99, []byte(line(4096)))
	list := h.errorsFor(ErrorFilter{Project: "shop", Environment: "production", Service: "web"}, 2)
	var fe apitypes.ErrorIssue
	for _, i := range list.Issues {
		if i.Source == apitypes.ErrorFromFrontend {
			fe = i
		}
	}
	if fe.Fingerprint != "fe:00000000000000ff" || fe.Count != 2 || fe.Title != "TypeError: x is undefined" || fe.Culprit != "total (/assets/cart.js)" || fe.FirstRelease != 1 {
		t.Fatalf("frontend issue = %+v (all %+v)", fe, list.Issues)
	}
	if _, ok := h.c.alerting.Open("errors:" + itoa(h.serviceID(web)) + ":new:" + itoa(fe.ID)); ok {
		t.Fatal("a frontend issue alerted besides analytics' own new-error alert")
	}
}

// Resolving a browser error's issue resolves the "new error" alert Dock
// Analytics raised for its group, so a regression's alert isn't the
// second one open for it.
func TestResolveFrontendErrorResolvesSiteAlert(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	h.deploy(web, "nginx:1")
	h.domain(web, "shop.example.com")
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	r, _ := analyticsRoute(h, "shop.example.com")
	var site, svc, rel int64
	_, _ = fmt.Sscanf(r.Tag, "%d.%d.%d", &site, &svc, &rel)
	h.c.sitewatch.Forwarded(h.ctx, analytics.WriteResult{NewErrors: []analytics.NewError{{Site: site, Group: "00000000000000ff", Type: "TypeError", Message: "x is undefined", Path: "/cart"}}}, nil)
	key := sitewatch.NewErrorKey + itoa(site) + ":00000000000000ff"
	h.openAlert(key, true)
	h.c.frontendErrors(h.c.localID, fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"k":4,"n":"x is undefined","p":"/cart","v":1,"er":{"ty":"TypeError","fr":"total (/assets/cart.js)","g":255}}`,
		time.Now().UnixMilli(), site, svc, rel))
	issue := h.errorsFor(ErrorFilter{}, 1).Issues[0]
	if _, err := h.c.ResolveError(h.ctx, testSystem, issue.ID); err != nil {
		t.Fatal(err)
	}
	h.openAlert(key, false)

	// Ignored, the group gets no alert when Dock Analytics reports it new
	// again after forgetting it.
	if _, err := h.c.IgnoreError(h.ctx, testSystem, issue.ID, apitypes.IgnoreErrorRequest{}); err != nil {
		t.Fatal(err)
	}
	h.c.sitewatch.Forwarded(h.ctx, analytics.WriteResult{NewErrors: []analytics.NewError{{Site: site, Group: "00000000000000ff", Type: "TypeError", Message: "x is undefined", Path: "/cart"}}}, nil)
	h.openAlert(key, false)
}

// One issue carries its week of hourly counts, its service's releases
// that went live in that week and, for a browser error, the site and
// group whose analytics say where it happened.
func TestErrorDetailWeek(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Port: 8080})
	rel := h.deploy(web, "nginx:1")
	h.domain(web, "shop.example.com")
	if _, err := h.c.EnableServiceAnalytics(h.ctx, testSystem, web); err != nil {
		t.Fatal(err)
	}
	r, _ := analyticsRoute(h, "shop.example.com")
	var site, svc, relID int64
	_, _ = fmt.Sscanf(r.Tag, "%d.%d.%d", &site, &svc, &relID)
	h.c.frontendErrors(h.c.localID, fmt.Appendf(nil, `{"t":%d,"s":%d,"sv":%d,"rl":%d,"k":4,"n":"x is undefined","p":"/cart","v":1,"er":{"ty":"TypeError","fr":"total (/assets/cart.js)","g":255}}`,
		time.Now().UnixMilli(), site, svc, relID))
	issue := h.errorsFor(ErrorFilter{}, 1).Issues[0]
	from, _ := usualWindow(time.Now())
	if err := h.c.store.AddErrorCount(h.ctx, store.AddErrorCountParams{IssueID: issue.ID, Hour: from + 3600, Count: 7}); err != nil {
		t.Fatal(err)
	}

	d, err := h.c.GetError(h.ctx, testSystem, issue.ID)
	if err != nil {
		t.Fatal(err)
	}
	n, at := len(d.Week), (from+3600-d.WeekFrom.Unix())/3600
	if n != 7*24 || at < 0 || at > 1 || d.Week[at] != 7 || d.Week[n-2]+d.Week[n-1] != 1 || !slices.Equal(d.Week[n-errorTrendHours:], d.Trend) {
		t.Fatalf("week = %v, trend %v", d.Week, d.Trend)
	}
	if len(d.Releases) != 1 || d.Releases[0].Number != rel.Number {
		t.Fatalf("releases = %+v", d.Releases)
	}
	if d.Site != "shop.example.com" || d.Group != "00000000000000ff" {
		t.Fatalf("site %q, group %q", d.Site, d.Group)
	}
}

// A flood of distinct errors is bounded: the sink keeps 50 fingerprints
// per service, a tick opens 10 issues per service, and a service has at
// most three error alerts open. The flood goes into a sink of its own and
// is written as a tick writes it, so the daemon's own statistics tick
// (once a minute) can't take part of it midway.
func TestErrorFloodIsBounded(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	var sink errorSink
	at := time.Now()
	for i := range 80 {
		title := "error " + strconv.Itoa(i)
		sink.add(h.serviceID(web), "fp-"+title, pendingError{source: apitypes.ErrorFromLogs, title: title, count: 1, first: at, last: at, release: 1})
	}
	batch, dropped := sink.take()
	if len(batch) != maxPendingPerService || dropped != 80-maxPendingPerService {
		t.Fatalf("pending = %d, dropped %d; want %d and %d", len(batch), dropped, maxPendingPerService, 80-maxPendingPerService)
	}
	events, err := h.c.writeErrors(h.ctx, batch, at.Add(errorQuiet))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		h.c.issueAlert(h.ctx, e, at)
	}
	list, err := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{})
	if err != nil || len(list.Facets) != 1 || list.Facets[0].Issues != maxNewIssues {
		t.Fatalf("facets = %+v, %v; want %d issues", list.Facets, err, maxNewIssues)
	}
	prefix := "errors:" + itoa(h.serviceID(web)) + ":"
	open := h.c.alerting.Find(func(a store.Alert) bool { return strings.HasPrefix(a.Key, prefix) })
	if len(open) != errorAlertsPerService {
		t.Fatalf("%d error alerts open, want %d", len(open), errorAlertsPerService)
	}
}

// A release that fails its health check opens an issue for what its app
// really logged, and none for the noise of the failed deploy: the app's
// lines about Dock's probe getting a 404, and what it first wrote while
// Dock stopped it. While it deploys its errors wait in the sink. The
// probe's line in the release that is live is an issue.
func TestFailedReleaseErrorsKeepTheRealOnes(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	h.deploy(web, "app:1")
	svc := h.serviceID(web)
	cfg, err := h.c.sealConfig(releaseConfig{HealthCheckPath: "/health"}, svc, 2)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := h.c.store.CreateRelease(h.ctx, store.CreateReleaseParams{ServiceID: svc, Number: 2, Source: "image", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	logged := func(title string, when time.Time) pendingError {
		return pendingError{source: apitypes.ErrorFromLogs, title: title, count: 3, first: when, last: when, release: 2}
	}
	stop := at.Add(10 * time.Second)
	add := func(sink *errorSink) {
		sink.add(svc, "fp-probe", logged(`error: GET /health 404`, at))
		sink.add(svc, "fp-crash", logged(`panic: no DATABASE_URL`, at))
		sink.add(svc, "fp-other", logged(`error: GET /healthz 404 not found`, at))
		sink.add(svc, "fp-shutdown", logged(`error: connection closed during shutdown`, stop.Add(time.Second)))
	}
	// Batches come from a sink of the test's own, so the daemon's
	// statistics tick can't write one first; only held errors go back
	// into the daemon's.
	write := func(sink *errorSink) []issueEvent {
		t.Helper()
		batch, _ := sink.take()
		events, err := h.c.writeErrors(h.ctx, batch, at)
		if err != nil {
			t.Fatal(err)
		}
		return events
	}
	titles := func() []string {
		t.Helper()
		list, err := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, i := range list.Issues {
			out = append(out, i.Title)
		}
		slices.Sort(out)
		return out
	}

	var sink errorSink
	add(&sink)
	if events := write(&sink); len(events) != 0 || len(titles()) != 0 {
		t.Fatalf("while release 2 deploys: %d alerts, issues %q; want none", len(events), titles())
	}
	h.c.stops.mark(releaseKey{svc, 2}, stop)
	if err := h.c.store.FailRelease(h.ctx, store.FailReleaseParams{Error: "health check failed", ErrorCode: string(apitypes.CodeHealthCheckFailed), FinishedAt: new(at), ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	// The held errors went back into the daemon's sink: the app's own
	// become issues, the deploy's noise goes.
	want := []string{`error: GET /healthz 404 not found`, `panic: no DATABASE_URL`}
	if events := write(&h.c.issues); len(events) != 2 || !slices.Equal(titles(), want) {
		t.Fatalf("after release 2 failed: %d alerts, issues %q; want 2 and %q", len(events), titles(), want)
	}
	if batch, _ := h.c.issues.take(); len(batch) != 0 {
		t.Fatalf("a failed release's errors stay in the sink: %d", len(batch))
	}

	probe := logged(`error: GET /health 404`, at)
	probe.release = 1
	sink.add(svc, "fp-probe", probe)
	if events := write(&sink); len(events) != 1 || len(titles()) != 3 {
		t.Fatalf("in the live release: %d alerts, issues %q; want 1 alert and 3 issues", len(events), titles())
	}
}

// A person's changes count from their seen time, or the last day if they
// never looked; marking seen clears them until an issue is new again.
// Seen times are per person, and the list carries the releases that went
// live since a time.
func TestErrorChangesSinceSeen(t *testing.T) {
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	rel := h.deploy(web, "app:1")
	h.sinkError(web, "db down", time.Now())
	h.errorsFor(ErrorFilter{}, 1)

	ada := h.in(h.member("ada@x", map[string]apitypes.Scope{"test": apitypes.ScopeRead}), "test")
	bob := h.in(h.member("bob@x", map[string]apitypes.Scope{"test": apitypes.ScopeRead}), "test")
	changes := func(a Actor, want int) apitypes.ErrorChanges {
		t.Helper()
		got, err := h.c.ErrorChanges(h.ctx, a)
		if err != nil || got.Changes != want {
			t.Fatalf("changes = %+v, %v; want %d", got, err, want)
		}
		return got
	}
	if got := changes(ada, 1); got.SeenAt != nil {
		t.Fatalf("never looked, seen at %v", got.SeenAt)
	}
	seen, err := h.c.MarkErrorsSeen(h.ctx, ada)
	if err != nil || seen.SeenAt == nil {
		t.Fatalf("mark seen = %+v, %v", seen, err)
	}
	changes(ada, 0)
	changes(bob, 1)

	h.sinkError(web, "cart total is NaN", time.Now().Add(-time.Minute))
	issues := h.errorsFor(ErrorFilter{}, 2).Issues
	changes(ada, 1)
	if _, err := h.c.MarkErrorsSeen(h.ctx, ada); err != nil {
		t.Fatal(err)
	}

	quiet := issues[0].ID
	h.exec("UPDATE error_issues SET first_seen = ? WHERE id = ?", time.Now().Add(-4*24*time.Hour).UTC(), quiet)
	_, before := usualWindow(time.Now())
	for hr := before - 4*24*3600; hr <= before+3600; hr += 3600 {
		n := int64(3)
		if hr > before {
			n = 412
		}
		if err := h.c.store.AddErrorCount(h.ctx, store.AddErrorCountParams{IssueID: quiet, Hour: hr, Count: n}); err != nil {
			t.Fatal(err)
		}
	}
	changes(ada, 1)
	if _, err := h.c.MarkErrorsSeen(h.ctx, ada); err != nil {
		t.Fatal(err)
	}
	changes(ada, 0)

	if _, err := h.c.MarkErrorsSeen(h.ctx, testSystem); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("the system marked errors seen: %v", err)
	}

	list, err := h.c.ListErrors(h.ctx, ada, ErrorFilter{Since: time.Now().Add(-time.Hour)})
	if err != nil || len(list.Releases) != 1 || list.Releases[0].Number != rel.Number || list.Releases[0].Service != "web" {
		t.Fatalf("releases since an hour ago = %+v, %v", list.Releases, err)
	}
	if list, _ := h.c.ListErrors(h.ctx, ada, ErrorFilter{}); list.Releases != nil {
		t.Fatalf("releases without since = %+v", list.Releases)
	}
}
