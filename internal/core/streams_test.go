package core

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
)

// Grep and Stderr filter every source of a release's output (the live
// container, a replaced release's archive and a failed release's kept
// lines), after Tail, and send nothing when no line matches.
func TestServiceLogsFilter(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{})
	write := func(ctr string) {
		h.rt.AddLogs(ctr, "GET /health 200")
		h.rt.AddStderr(ctr, "error: db timeout")
		h.rt.AddLogs(ctr, "GET /api error 500")
		h.rt.AddStderr(ctr, "warn: slow query")
	}
	replaced := h.deploy(web, "app:1")
	write(h.ctr(web, replaced.Number))
	live := h.deploy(web, "app:2")
	write(h.ctr(web, live.Number))
	waitOps(t, h.rt, "remove "+h.ctr(web, replaced.Number))

	release := h.rt.HoldHealthChecks()
	defer release()
	failed, err := h.c.DeployImage(h.ctx, testSystem, web, apitypes.DeployImageRequest{Image: "app:3"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(web, failed.Number, apitypes.ReleaseHealthChecking)
	write(h.ctr(web, failed.Number))
	h.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("connection refused") })
	release()
	if failed = h.wait(web, failed.Number); failed.Status != apitypes.ReleaseFailed {
		t.Fatalf("release %d is %s", failed.Number, failed.Status)
	}

	for _, tc := range []struct {
		name string
		q    LogQuery
		want []string
	}{
		{"grep", LogQuery{Grep: "error"}, []string{"error: db timeout", "GET /api error 500"}},
		{"upper case is exact", LogQuery{Grep: "Error"}, nil},
		{"stderr", LogQuery{Stderr: true}, []string{"error: db timeout", "warn: slow query"}},
		{"both", LogQuery{Grep: "error", Stderr: true}, []string{"error: db timeout"}},
		{"after tail", LogQuery{Tail: 2, Grep: "error"}, []string{"GET /api error 500"}},
	} {
		for _, rel := range []apitypes.Release{replaced, live, failed} {
			q := tc.q
			q.Release = rel.Number
			stream, err := h.c.ServiceLogs(h.ctx, testSystem, web, q)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			sends := 0
			err = stream(h.ctx, func() {}, func(ls ...apitypes.LogLine) error {
				sends++
				for _, l := range ls {
					got = append(got, l.Text)
				}
				return nil
			})
			if err != nil || !slices.Equal(got, tc.want) || (got == nil && sends != 0) {
				t.Errorf("%s, release %d: %d sends of %q, %v; want %q", tc.name, rel.Number, sends, got, err, tc.want)
			}
		}
	}

	until := time.Now()
	h.rt.AddLogs(h.ctr(web, live.Number), "GET /after 200")
	got, err := h.readLogs(testSystem, web, LogQuery{Release: live.Number, Until: until})
	if err != nil || len(got) != 4 || got[3] != "warn: slow query" {
		t.Errorf("until = %+v, %v; want the 4 lines before it", got, err)
	}
	if _, err := h.readLogs(testSystem, web, LogQuery{Follow: true, Until: until}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("follow with until: %v", err)
	}
}

// A log stream that fails partway returns its error after the lines it
// got; one that ends returns none.
func TestSendLogsReportsAFailedStream(t *testing.T) {
	t.Parallel()
	lost := errors.New("connection lost")
	for _, failed := range []error{nil, lost} {
		lines := make(chan node.LogLine, 2)
		lines <- node.LogLine{Stream: "stdout", Text: "ready"}
		if failed != nil {
			lines <- node.LogLine{Err: failed}
		}
		close(lines)
		var got []string
		err := sendLogs(lines, nil, LogQuery{}, func(ls ...apitypes.LogLine) error {
			for _, l := range ls {
				got = append(got, l.Text)
			}
			return nil
		})
		if !errors.Is(err, failed) || !slices.Equal(got, []string{"ready"}) {
			t.Errorf("a stream that ended with %v = %q, %v", failed, got, err)
		}
	}
}

// Grep sees lines as masked for the actor, so it can't probe for a
// secret value the actor may not reveal.
func TestServiceLogsGrepAfterMasking(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := secretService(t, h)
	if got, err := h.readLogs(readerActor, web, LogQuery{Grep: leakedKey}); err != nil || got != nil {
		t.Errorf("reader's grep for the secret = %q, %v", got, err)
	}
	if got, err := h.readLogs(testSystem, web, LogQuery{Grep: leakedKey}); err != nil || len(got) != 1 {
		t.Errorf("admin's grep for the secret = %q, %v", got, err)
	}
}

// Grep is smart case: all lower case matches any case.
func TestGrepMatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text, pat string
		want      bool
	}{
		{"TypeError: x is undefined", "error", true},
		{"ERROR db down", "error", true},
		{"TypeError: x is undefined", "Error", true},
		{"ERROR db down", "Error", false},
		{"all fine", "error", false},
		{"anything", "", true},
	} {
		if got := grepMatch(tc.text, tc.pat); got != tc.want {
			t.Errorf("grepMatch(%q, %q) = %v, want %v", tc.text, tc.pat, got, tc.want)
		}
	}
}

// A person or a token follows maxActorStreams live streams at once and no
// more: the next is refused, a closed one gives its place back, and
// someone else's are their own.
func TestEventStreamsAreBounded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	tok := h.token(testSystem, apitypes.CreateTokenRequest{Name: "watcher", Scope: apitypes.ScopeRead})
	var streams []Stream[LiveEvent]
	for i := range maxActorStreams {
		s, err := h.c.Events(h.ctx, tok, EventFilter{})
		if err != nil {
			t.Fatalf("stream %d: %v", i+1, err)
		}
		streams = append(streams, s)
	}
	if _, err := h.c.Events(h.ctx, tok, EventFilter{}); CodeOf(err) != apitypes.CodeRateLimited {
		t.Fatalf("one stream more than the bound: %v", err)
	}
	other := h.token(testSystem, apitypes.CreateTokenRequest{Name: "other", Scope: apitypes.ScopeRead})
	theirs, err := h.c.Events(h.ctx, other, EventFilter{})
	if err != nil {
		t.Fatalf("another token's stream: %v", err)
	}
	// A stream that ends gives its place back.
	ended, cancel := context.WithCancel(h.ctx)
	cancel()
	for _, s := range []Stream[LiveEvent]{streams[0], theirs} {
		if err := s(ended, func() {}, func(...LiveEvent) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	next, err := h.c.Events(h.ctx, tok, EventFilter{})
	if err != nil {
		t.Fatalf("a stream after one ended: %v", err)
	}
	for _, s := range streams[1:] {
		_ = s(ended, func() {}, func(...LiveEvent) error { return nil })
	}
	_ = next(ended, func() {}, func(...LiveEvent) error { return nil })
	if h.c.streams.total != 0 || len(h.c.streams.by) != 0 {
		t.Fatalf("streams still counted after all ended: %d, %v", h.c.streams.total, h.c.streams.by)
	}
}

// On the demo every visitor is the same user: streams are bounded per
// session there, so one visitor's tabs leave room for the next visitor's.
func TestDemoStreamsAreBoundedPerSession(t *testing.T) {
	t.Parallel()
	s := streamCounts{perSession: true}
	visitor := Actor{UserID: 1, SessionID: 1}
	for i := range maxActorStreams {
		if _, err := s.open(visitor); err != nil {
			t.Fatalf("stream %d: %v", i+1, err)
		}
	}
	if _, err := s.open(visitor); CodeOf(err) != apitypes.CodeRateLimited {
		t.Fatalf("one stream more than the bound: %v", err)
	}
	if _, err := s.open(Actor{UserID: 1, SessionID: 2}); err != nil {
		t.Fatalf("the next visitor's stream: %v", err)
	}
}

// A stream without build log lines gets every other event during a build
// too long for its buffer; one with them falls behind and is told so.
func TestEventsWithoutBuildLogDontLag(t *testing.T) {
	h := newHarness(t)
	build := func() {
		for i := range 2 * subscriptionBuffer {
			h.c.bus.publish(busEvent{orgID: 1, projectID: 1, envID: 1, serviceID: 1, ev: apitypes.Event{
				Type: apitypes.EventBuildLog, BuildLog: &apitypes.BuildLogLine{ReleaseNumber: 1, Seq: i, Text: "compiling"},
			}})
		}
		h.c.bus.publish(busEvent{orgID: 1, projectID: 1, envID: 1, serviceID: 1, ev: apitypes.Event{
			Type: apitypes.EventRelease, Release: &apitypes.Release{Number: 1, Status: apitypes.ReleaseActive},
		}})
	}
	for _, tc := range []struct {
		filter EventFilter
		want   map[apitypes.EventType]int
	}{
		{EventFilter{}, map[apitypes.EventType]int{apitypes.EventLagged: 1, apitypes.EventBuildLog: subscriptionBuffer}},
		{EventFilter{NoBuildLog: true}, map[apitypes.EventType]int{apitypes.EventRelease: 1}},
	} {
		stream, err := h.c.Events(h.ctx, testSystem, tc.filter)
		if err != nil {
			t.Fatal(err)
		}
		got := map[apitypes.EventType]int{}
		sent := errors.New("sent")
		// ready runs once the stream is subscribed and before it reads, so
		// the whole build is queued by the first send.
		err = stream(h.ctx, build, func(evs ...LiveEvent) error {
			for _, ev := range evs {
				got[ev.Type]++
			}
			return sent
		})
		if !errors.Is(err, sent) || !maps.Equal(got, tc.want) {
			t.Errorf("%+v: got %v, %v; want %v", tc.filter, got, err, tc.want)
		}
	}
}
