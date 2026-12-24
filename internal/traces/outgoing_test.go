package traces

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/NordTempo/tempoDock/internal/node"
)

type clientSpan struct {
	trace      byte
	id, parent uint64
	kind       tracepb.Span_SpanKind
	failed     bool
	attrs      []*common.KeyValue
}

func send(t *testing.T, in *Ingest, spans ...clientSpan) {
	t.Helper()
	id := func(n uint64) []byte { return binary.BigEndian.AppendUint64(nil, n) }
	out := make([]*tracepb.Span, len(spans))
	for i, s := range spans {
		out[i] = &tracepb.Span{
			TraceId: bytes.Repeat([]byte{s.trace + 1}, 16), SpanId: id(s.id), Name: "GET", Kind: tracepb.Span_SPAN_KIND_CLIENT,
			StartTimeUnixNano: 1_800_000_000_000_000_000, EndTimeUnixNano: 1_800_000_000_030_000_000, Attributes: s.attrs,
		}
		if s.kind != 0 {
			out[i].Kind = s.kind
		}
		if s.parent != 0 {
			out[i].ParentSpanId = id(s.parent)
		}
		if s.failed {
			out[i].Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
		}
	}
	body, err := proto.Marshal(&collector.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: out}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if w := post(in, TracesPath, "application/x-protobuf", Mint(testKey, testClaims), body, false); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
}

func drain(t *testing.T, in *Ingest) []node.ReleaseOutgoing {
	t.Helper()
	out, err := in.DrainOutgoing(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Every client span of an HTTP request to another site is counted once,
// from new and old SDK attributes, whatever the sampler keeps.
func TestOutgoingCounts(t *testing.T) {
	in, _ := newIngest()
	in.Limits.ServiceRate = 1 // most spans are rejected; their requests still happened
	get := func(url string, status int64) []*common.KeyValue {
		return []*common.KeyValue{str("http.request.method", "GET"), str("url.full", url), num("http.response.status_code", status)}
	}
	send(t, in,
		clientSpan{id: 1, attrs: get("https://api.example/v1/orders/1234?key=s3cret", 200)},
		clientSpan{id: 2, attrs: get("https://API.example:443/v1/orders/77", 429)},
		clientSpan{id: 3, attrs: []*common.KeyValue{str("http.method", "POST"), str("http.url", "https://bot:pw@api.example/v1/orders"), num("http.status_code", 503)}},
		clientSpan{id: 4, failed: true, attrs: []*common.KeyValue{str("http.request.method", "GET"), str("server.address", "down.example"), num("server.port", 8443), str("url.path", "/")}},
		// A library's request inside another's: once.
		clientSpan{id: 5, parent: 6, attrs: get("https://twice.example/", 204)},
		clientSpan{id: 6, attrs: get("https://twice.example/", 204)},
		// Another path, or another trace with the same span ID: twice.
		clientSpan{id: 12, parent: 13, attrs: get("https://nested.example/token", 200)},
		clientSpan{id: 13, attrs: get("https://nested.example/data", 200)},
		clientSpan{trace: 1, id: 14, parent: 15, attrs: get("https://nested.example/data", 200)},
		clientSpan{id: 15, attrs: get("https://nested.example/data", 200)},
		// 443 is only HTTPS's own port.
		clientSpan{id: 16, attrs: get("http://plain.example:443/", 200)},
		// Not requests to other sites.
		clientSpan{id: 7, attrs: get("http://api:3000/", 200)},
		clientSpan{id: 8, attrs: get("http://127.0.0.1:3000/", 200)},
		clientSpan{id: 9, attrs: append(get("https://search.example/_search", 200), str("db.system.name", "elasticsearch"))},
		clientSpan{id: 10, kind: tracepb.Span_SPAN_KIND_SERVER, attrs: get("https://shop.example/", 200)},
		clientSpan{id: 11, attrs: []*common.KeyValue{str("server.address", "db.example")}},
	)
	lat := func(n uint64) (l [len(node.LatencyBounds) + 1]uint64) {
		l[node.LatencyBucket(30e6)] = n
		return l
	}
	want := []node.ReleaseOutgoing{{Service: 4, Release: 5, Hosts: []node.OutgoingHost{
		{Host: "nested.example", Requests: 4, Duration: 120e6, Latency: lat(4),
			Answers: []node.OutgoingAnswer{{Status: 200, Requests: 4}},
			Paths:   []node.OutgoingPath{{Method: "GET", Path: "/data", Requests: 3}, {Method: "GET", Path: "/token", Requests: 1}}},
		{Host: "api.example", Requests: 3, Refused: 1, Failed: 1, Duration: 90e6, Latency: lat(3),
			Answers: []node.OutgoingAnswer{{Status: 200, Requests: 1}, {Status: 429, Requests: 1}, {Status: 503, Requests: 1}},
			Paths:   []node.OutgoingPath{{Method: "GET", Path: "/v1/orders/:id", Requests: 2, Refused: 1}, {Method: "POST", Path: "/v1/orders", Requests: 1}}},
		{Host: "down.example:8443", Requests: 1, Failed: 1, Duration: 30e6, Latency: lat(1),
			Answers: []node.OutgoingAnswer{{Requests: 1}}, Paths: []node.OutgoingPath{{Method: "GET", Path: "/", Requests: 1}}},
		{Host: "plain.example:443", Requests: 1, Duration: 30e6, Latency: lat(1),
			Answers: []node.OutgoingAnswer{{Status: 200, Requests: 1}}, Paths: []node.OutgoingPath{{Method: "GET", Path: "/", Requests: 1}}},
		{Host: "twice.example", Requests: 1, Duration: 30e6, Latency: lat(1),
			Answers: []node.OutgoingAnswer{{Status: 204, Requests: 1}}, Paths: []node.OutgoingPath{{Method: "GET", Path: "/", Requests: 1}}},
	}}}
	if got := drain(t, in); !reflect.DeepEqual(got, want) {
		t.Errorf("counted\n%+v\nwant\n%+v", got, want)
	}
	if again := drain(t, in); len(again) != 0 {
		t.Errorf("a second drain = %+v, want none", again)
	}
	// Sending spans without calling anyone still says it is traced.
	send(t, in, clientSpan{id: 1, kind: tracepb.Span_SPAN_KIND_SERVER})
	if got := drain(t, in); len(got) != 1 || got[0].Service != 4 || len(got[0].Hosts) != 0 {
		t.Errorf("without requests = %+v", got)
	}
}

// An export without spans doesn't say a service is traced, and no more
// releases are kept than a drain can carry.
func TestOutgoingReleases(t *testing.T) {
	in, _ := newIngest()
	send(t, in)
	if got := drain(t, in); len(got) != 0 {
		t.Errorf("without spans = %+v", got)
	}
	for release := range int64(node.MaxOutgoingReleases + 1) {
		in.outgoing.add(Claims{Service: 4, Release: release}, nil)
	}
	if got := drain(t, in); len(got) != node.MaxOutgoingReleases {
		t.Errorf("%d releases, want %d", len(got), node.MaxOutgoingReleases)
	}
}

// The spans Dock keeps say which site they called, as the counts do.
func TestSpansNameTheirHost(t *testing.T) {
	in, sp := newIngest()
	send(t, in,
		clientSpan{id: 1, attrs: []*common.KeyValue{str("http.request.method", "GET"), str("url.full", "https://API.example:8443/bot12:AbC/send?q=shoes")}},
		clientSpan{id: 2, attrs: []*common.KeyValue{str("http.request.method", "GET"), str("server.address", "api.example"), str("url.path", "/cb#access_token=abc def")}},
		clientSpan{id: 3, attrs: []*common.KeyValue{str("db.system", "mysql"), str("server.address", "db.example")}})
	got := sp.spans(t)
	var hosts []string
	for _, s := range got {
		hosts = append(hosts, s.Host+" "+s.HostPath+" "+s.Route)
	}
	if want := []string{"api.example:8443 /:id/send ", "api.example /cb ", "  "}; !slices.Equal(hosts, want) {
		t.Errorf("hosts = %q, want %q", hosts, want)
	}
	if strings.Contains(string(got[1].Attrs), "token") {
		t.Errorf("a path's fragment is kept: %s", got[1].Attrs)
	}
}

// Hosts past the cap are counted together, so an app that visits the
// whole web still has its total right.
func TestOutgoingHostCap(t *testing.T) {
	in, _ := newIngest()
	spans := make([]clientSpan, node.MaxOutgoingHosts+50)
	for i := range spans {
		spans[i] = clientSpan{id: uint64(i + 1), attrs: []*common.KeyValue{str("http.request.method", "GET"), str("url.full", fmt.Sprintf("https://site%d.example/", i))}}
	}
	send(t, in, spans...)
	hosts := drain(t, in)[0].Hosts
	if len(hosts) != node.MaxOutgoingHosts+1 || hosts[0].Host != "" || hosts[0].Requests != 50 || hosts[0].Paths != nil {
		t.Errorf("%d hosts, the first %+v; want %d and the other 50 together", len(hosts), hosts[0], node.MaxOutgoingHosts+1)
	}
}

func TestOutgoingPath(t *testing.T) {
	for path, want := range map[string]string{
		"":                                    "/",
		"/v1/chat/completions":                "/v1/chat/completions",
		"/admin/api/2024-01/orders.json":      "/admin/api/2024-01/orders.json",
		"/users/42":                           "/users/:id",
		"/bot123456:AAExampleTok/sendMessage": "/:id/sendMessage",
		"/services/T0ABCDEF1/B0ABCDEF2/sKq":   "/services/:id/:id/sKq",
		"/hooks/abcdefghijklmnopqrstuvwx":     "/hooks/:id",
		"/c/3f2a9b1c":                         "/c/:id",
		"/hooks/k3x9q2m7ztab":                 "/hooks/:id",
		"/hooks/AbCdEfGhIjKlMnOp":             "/hooks/:id",
		"/api/getWebhookInfo":                 "/api/getWebhookInfo",
		"/v1/models/gpt-4o-mini":              "/v1/models/gpt-4o-mini",
		"/to/someone@example.com":             "/to/:id",
		"/a%2Fb/x":                            "/:id/x",
	} {
		if got := outgoingPathOf(path); got != want {
			t.Errorf("%q = %q, want %q", path, got, want)
		}
	}
}
