package core

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/errorissues"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// traceSecret is a secret value JSON escapes, a quote and a backslash in
// it, so masking must work on decoded values.
const traceSecret = `sk-live-"0123\\456789`

// tracedService deploys shop/production/<name> with a secret variable and
// returns the IDs its spans carry: org, project, environment, service and
// release 1.
func tracedService(t *testing.T, h *harness, name string) analytics.Span {
	t.Helper()
	ref := h.service(name, apitypes.CreateServiceRequest{})
	if _, err := h.c.SetVariables(h.ctx, testSystem, EnvRef{"shop", "production"}, apitypes.SetVariablesRequest{Service: name, Set: map[string]string{"API_KEY": traceSecret}, Apply: true}); err != nil {
		t.Fatal(err)
	}
	h.wait(ref, h.deploy(ref, "nginx:1").Number)
	p, err := h.store.GetProjectByName(h.ctx, store.GetProjectByNameParams{OrgID: 1, Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	e, err := h.store.GetEnvironmentByName(h.ctx, store.GetEnvironmentByNameParams{ProjectID: p.ID, Name: "production"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := h.store.GetServiceByName(h.ctx, store.GetServiceByNameParams{EnvironmentID: e.ID, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.store.GetReleaseByNumber(h.ctx, store.GetReleaseByNumberParams{ServiceID: s.ID, Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	return analytics.Span{Org: 1, Project: p.ID, Env: e.ID, Service: s.ID, Release: r.ID}
}

// spool appends spans to the server's spans spool, as the ingest does.
func spool(t *testing.T, h *harness, spans ...analytics.Span) {
	t.Helper()
	for _, sp := range spans {
		b, err := json.Marshal(sp)
		if err != nil {
			t.Fatal(err)
		}
		h.rt.AppendSpans(b)
	}
}

func TestReadingTraces(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ref := ServiceRef{"shop", "production", "web"}
	if _, err := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{}); CodeOf(err) != apitypes.CodeNotFound && CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("before anything: %v", err)
	}
	web := tracedService(t, h, "web")
	api := tracedService(t, h, "api")
	if l, err := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{}); err != nil || !l.TracingOff {
		t.Fatalf("tracing off: %+v, %v", l, err)
	}
	if _, err := h.c.EnableTraces(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	start := now().Add(-time.Minute).UnixMicro()
	// web's request calls api, which fails with the secret in its message.
	entry := web
	entry.Trace, entry.ID, entry.Start, entry.Duration, entry.Name, entry.Kind, entry.Entry = analytics.TraceID{15: 1}, 1, start, 300_000, "POST /orders", analytics.SpanServer, true
	entry.Method, entry.Route, entry.HTTPStatus = "POST", "/orders", 500
	call := api
	call.Trace, call.ID, call.Parent, call.Start, call.Duration, call.Name, call.Kind, call.Entry, call.Status = entry.Trace, 2, 1, start+1000, 200_000, "INSERT orders", analytics.SpanServer, true, analytics.StatusError
	call.Attrs, _ = json.Marshal(map[string]string{"db.statement": "INSERT ... key=" + traceSecret})
	call.Events, _ = json.Marshal([]map[string]any{{"name": "exception", "at": 150000, "attrs": map[string]any{"exception.type": "QueryFailedError", "exception.message": "bad key " + traceSecret}}})
	quick := web
	quick.Trace, quick.ID, quick.Start, quick.Duration, quick.Name, quick.Kind, quick.Entry = analytics.TraceID{15: 2}, 3, start+5000, 2_000, "GET /", analytics.SpanServer, true
	spool(t, h, entry, call, quick)
	eventually(t, "the spans in the trace store", func() bool { ts := h.rt.TraceStore(); return ts != nil && len(ts.Spans()) == 3 })

	list, err := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Slowest: true})
	if err != nil || len(list.Traces) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if first := list.Traces[0]; first.Name != "POST /orders" || first.Release != 1 || first.DurationMS != 300 || !first.Error || first.Kind != "server" {
		t.Errorf("slowest first = %+v", first)
	}
	if l, _ := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Errors: true}); len(l.Traces) != 1 {
		t.Errorf("errors only: %+v", l.Traces)
	}
	if l, _ := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{SinceRelease: 1, SlowerThan: 100 * time.Millisecond}); len(l.Traces) != 1 {
		t.Errorf("since release 1, slower than 100 ms: %+v", l.Traces)
	}
	between := time.UnixMicro(start + 2000)
	if l, _ := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Until: between}); len(l.Traces) != 1 || l.Traces[0].Name != "POST /orders" {
		t.Errorf("until between the two: %+v", l.Traces)
	}
	if l, _ := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Since: between}); len(l.Traces) != 1 || l.Traces[0].Name != "GET /" {
		t.Errorf("since between the two: %+v", l.Traces)
	}
	if l, err := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Until: between.Add(-48 * time.Hour)}); err != nil || len(l.Traces) != 0 {
		t.Errorf("only an until, older than the range: %+v, %v", l.Traces, err)
	}
	if _, err := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Since: between, Until: between}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("an empty stretch: %v", err)
	}
	if _, err := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Range: "1y"}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("a year: %v", err)
	}

	refused := web
	refused.Trace, refused.ID, refused.Parent, refused.Start, refused.Kind, refused.HTTPStatus, refused.Host = entry.Trace, 4, 1, start+2000, analytics.SpanClient, 429, "api.example"
	refused.HostPath = "/v1/key-x"
	fine := refused
	fine.ID, fine.HTTPStatus = 5, 200
	spool(t, h, refused, fine)
	eventually(t, "the calls in the trace store", func() bool { return len(h.rt.TraceStore().Spans()) == 5 })
	if l, err := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Host: "api.example", Refused: true}); err != nil || len(l.Traces) != 1 || l.Traces[0].Route != "/v1/key-x" || l.Traces[0].HTTPStatus != 429 {
		t.Errorf("refused calls = %+v, %v", l.Traces, err)
	}
	if _, err := h.c.ListTraces(h.ctx, testSystem, ref, TraceFilter{Refused: true}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("refused without a host: %v", err)
	}

	// Who sees a host masked asks for it that way; its real name, for them
	// a guess, lists nothing.
	hidden := refused
	hidden.Trace, hidden.ID, hidden.Host = analytics.TraceID{15: 3}, 6, strings.ToLower(traceSecret)+".example"
	spool(t, h, hidden)
	eventually(t, "the hidden call in the trace store", func() bool { return len(h.rt.TraceStore().Spans()) == 6 })
	sent := h.sender(ref)
	sent.Hosts = []node.OutgoingHost{called(hidden.Host, 1, 1)}
	h.outgoingTick(newCollector(), now().Add(-10*time.Minute), sent)
	reader := Actor{Name: "reader", Kind: "token", Scope: apitypes.ScopeRead, OrgID: 1}
	for host, want := range map[string]int{"*****.example": 1, hidden.Host: 0, "api.example": 2} {
		if l, err := h.c.ListTraces(h.ctx, reader, ref, TraceFilter{Host: host}); err != nil || len(l.Traces) != want {
			t.Errorf("a reader's calls to %s = %+v, %v; want %d", host, l.Traces, err, want)
		}
	}

	// An admin sees the trace as stored; a reader who can't reveal secret
	// values gets them masked, as in logs.
	id := entry.Trace.String()
	tr, err := h.c.GetTrace(h.ctx, testSystem, ref, id, time.UnixMicro(start))
	if err != nil || len(tr.Spans) != 4 || tr.DurationMS != 300 {
		t.Fatalf("trace = %+v, %v", tr, err)
	}
	if sp := tr.Spans[1]; sp.Service != "api" || sp.Parent != tr.Spans[0].Span || sp.Status != "error" || sp.Attrs["db.statement"] != "INSERT ... key="+traceSecret ||
		len(sp.Events) != 1 || sp.Events[0].AtMS != 150 {
		t.Errorf("api's span = %+v", sp)
	}
	tr, err = h.c.GetTrace(h.ctx, reader, ref, id, time.Time{})
	if err != nil || tr.Spans[1].Attrs["db.statement"] != "INSERT ... key=*****" || tr.Spans[1].Events[0].Attrs["exception.message"] != "bad key *****" {
		t.Errorf("a reader's trace = %+v, %v", tr.Spans, err)
	}
	// A token limited to another environment sees neither the service
	// nor, through another, its spans.
	other := Actor{Name: "limited", Kind: "token", Scope: apitypes.ScopeRead, OrgID: 1, ProjectID: web.Project, EnvironmentID: web.Env + 1000}
	if _, err := h.c.GetTrace(h.ctx, other, ref, id, time.Time{}); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("a token of another environment: %v", err)
	}
	// Through a service that isn't in it, the trace isn't there.
	if _, err := h.c.GetTrace(h.ctx, testSystem, ServiceRef{"shop", "production", "api"}, quick.Trace.String(), time.Time{}); CodeOf(err) != apitypes.CodeNotFound {
		t.Errorf("another service's trace: %v", err)
	}
	if _, err := h.c.GetTrace(h.ctx, testSystem, ref, "nope", time.Time{}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("a bad ID: %v", err)
	}
}

// A trace of big spans opens: the trace store answers a page at a time,
// so 600 spans of 15 KB, 9 MB in all, never meet its 8 MB answer cap.
func TestBigTracesOpen(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := tracedService(t, h, "web")
	if _, err := h.c.EnableTraces(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	attrs, _ := json.Marshal(map[string]string{"db.statement": strings.Repeat("x", 15<<10)})
	start := now().Add(-time.Minute).UnixMicro()
	spans := make([]analytics.Span, 600)
	for i := range spans {
		sp := web
		sp.Trace, sp.ID, sp.Start, sp.Duration, sp.Name, sp.Attrs = analytics.TraceID{15: 9}, analytics.SpanID(i+1), start+int64(i), 10, "SELECT", attrs
		sp.Entry = i == 0
		spans[i] = sp
	}
	spool(t, h, spans...)
	eventually(t, "the spans in the trace store", func() bool { ts := h.rt.TraceStore(); return ts != nil && len(ts.Spans()) == 600 })
	tr, err := h.c.GetTrace(h.ctx, testSystem, ServiceRef{"shop", "production", "web"}, spans[0].Trace.String(), time.UnixMicro(start))
	if err != nil || len(tr.Spans) != 600 || tr.Truncated || tr.Spans[599].Span != analytics.SpanID(600).String() {
		t.Fatalf("trace: %d spans, truncated %v, %v", len(tr.Spans), tr.Truncated, err)
	}
}

// A failed release's diagnosis names its newest failed trace around the
// failure, read when the diagnosis is: SDKs send spans seconds later.
func TestDiagnosisNamesTheFailedTrace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := tracedService(t, h, "web")
	ref := ServiceRef{"shop", "production", "web"}
	if _, err := h.c.EnableTraces(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	h.rt.FailHealthCheck(func(node.ContainerSpec) error { return errors.New("health check: GET /health returned 500") })
	rel, err := h.c.DeployImage(h.ctx, testSystem, ref, apitypes.DeployImageRequest{Image: "shop:2"})
	if err != nil {
		t.Fatal(err)
	}
	if r := h.wait(ref, rel.Number); r.Status != apitypes.ReleaseFailed || r.Diagnosis == nil {
		t.Fatalf("release = %+v", r)
	}
	r2, err := h.store.GetReleaseByNumber(h.ctx, store.GetReleaseByNumberParams{ServiceID: web.Service, Number: rel.Number})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := h.c.GetRelease(h.ctx, testSystem, ref, rel.Number)
	if d, err := h.c.GetDiagnosis(h.ctx, testSystem, ref, got.Diagnosis.ID); err != nil || d.Trace != nil {
		t.Fatalf("before any span: %+v, %v", d.Trace, err)
	}
	probe := web
	probe.Release, probe.Trace, probe.ID, probe.Start, probe.Duration = r2.ID, analytics.TraceIDOf(0x646f636b70726265, 1), 1, now().UnixMicro(), 3_000
	probe.Name, probe.Kind, probe.Entry, probe.Method, probe.Route, probe.HTTPStatus, probe.Kept = "GET /health", analytics.SpanServer, true, "GET", "/health/"+traceSecret, 500, analytics.KeptError
	spool(t, h, probe)
	eventually(t, "the span in the trace store", func() bool { ts := h.rt.TraceStore(); return ts != nil && len(ts.Spans()) == 1 })
	d, err := h.c.GetDiagnosis(h.ctx, testSystem, ref, got.Diagnosis.ID)
	if err != nil || d.Trace == nil || d.Trace.ID != probe.Trace.String() || d.Trace.Name != "GET /health/"+traceSecret || d.Trace.HTTPStatus != 500 {
		t.Fatalf("diagnosis trace = %+v, %v", d.Trace, err)
	}
	// A reader who can't reveal secret values gets the trace's route masked.
	reader := Actor{Name: "reader", Kind: "token", Scope: apitypes.ScopeRead, OrgID: 1}
	if d, err := h.c.GetDiagnosis(h.ctx, reader, ref, got.Diagnosis.ID); err != nil || d.Trace == nil || d.Trace.Name != "GET /health/"+redact.Mask {
		t.Errorf("a reader's diagnosis trace = %+v, %v", d.Trace, err)
	}
}

// A log error's issue names its newest trace: a span whose exception has
// the issue's fingerprint (the ingest computes it as the log follower
// does), while tracing is on.
func TestErrorIssuesNameTheirLatestTrace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := tracedService(t, h, "web")
	if _, err := h.c.EnableTraces(h.ctx, testSystem); err != nil {
		t.Fatal(err)
	}
	at := now()
	h.c.errorIssues.Add(web.Service, "0123456789abcdef", errorissues.Error{Source: apitypes.ErrorFromLogs, Title: "QueryFailedError: timeout", Count: 1, First: at, Last: at, Release: 1})
	h.c.errorsTick(h.ctx, at)
	list, err := h.c.ListErrors(h.ctx, testSystem, ErrorFilter{})
	if err != nil || len(list.Issues) != 1 {
		t.Fatalf("issues = %+v, %v", list.Issues, err)
	}
	id := list.Issues[0].ID
	if d, err := h.c.GetError(h.ctx, testSystem, id); err != nil || d.LatestTrace != nil {
		t.Fatalf("before any span: %+v, %v", d.LatestTrace, err)
	}
	failing := web
	failing.Trace, failing.ID, failing.Start, failing.Name, failing.Status, failing.ErrorFP = analytics.TraceID{15: 7}, 1, at.Add(-time.Second).UnixMicro(), "INSERT orders", analytics.StatusError, "0123456789abcdef"
	other := failing
	other.Trace, other.ErrorFP = analytics.TraceID{15: 8}, "fedcba9876543210"
	spool(t, h, failing, other)
	eventually(t, "the spans in the trace store", func() bool { ts := h.rt.TraceStore(); return ts != nil && len(ts.Spans()) == 2 })
	d, err := h.c.GetError(h.ctx, testSystem, id)
	if err != nil || d.LatestTrace == nil || d.LatestTrace.ID != failing.Trace.String() || !d.LatestTrace.At.Equal(time.UnixMicro(failing.Start).UTC()) {
		t.Fatalf("latest trace = %+v, %v", d.LatestTrace, err)
	}
}
