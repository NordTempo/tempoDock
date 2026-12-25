package core

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/outgoing"
	"github.com/NordTempo/tempoDock/internal/node"
)

func (h *harness) outgoingTick(col *collector, at time.Time, releases ...node.ReleaseOutgoing) {
	h.t.Helper()
	<-h.c.stats.firstTick
	srv, err := h.store.GetServer(h.ctx, h.c.localID)
	if err != nil {
		h.t.Fatal(err)
	}
	col.samples = []serverSample{{srv: srv, outgoing: releases}}
	h.c.outgoingTick(h.ctx, col, at, at.Truncate(time.Minute).Unix()-statsMinute)
}

func (h *harness) sender(ref ServiceRef) node.ReleaseOutgoing {
	h.t.Helper()
	ss, err := h.c.loadService(h.ctx, 1, ref)
	if err != nil {
		h.t.Fatal(err)
	}
	rel, err := h.store.GetActiveRelease(h.ctx, ss.svc.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return node.ReleaseOutgoing{Service: ss.svc.ID, Release: rel.ID}
}

func called(host string, requests, refused uint64) node.OutgoingHost {
	return node.OutgoingHost{
		Host: host, Requests: requests, Refused: refused, Duration: time.Duration(requests) * 30 * time.Millisecond,
		Latency: [latencyBuckets]uint64{3: requests},
		Answers: []node.OutgoingAnswer{{Status: 200, Requests: requests - refused}, {Status: 429, Requests: refused}},
		Paths:   []node.OutgoingPath{{Method: "GET", Path: "/v1/things/:id", Requests: requests, Refused: refused}},
	}
}

// What a server's ingest counted is kept by host, in five-minute and hour
// points, for the services of that server only and without calls to the
// environment's own domains.
func TestOutgoingTickStoresAndServes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web, api := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"}), h.service("api", apitypes.CreateServiceRequest{Image: "app:1"})
	if _, err := h.c.AddDomain(h.ctx, testSystem, api, apitypes.AddDomainRequest{Hostname: "api.shop.example"}); err != nil {
		t.Fatal(err)
	}
	h.deploy(web, "app:1")
	h.deploy(api, "app:1")
	read := func(q OutgoingQuery) apitypes.ServiceOutgoing {
		t.Helper()
		got, err := h.c.ServiceOutgoing(h.ctx, testSystem, web, q)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(OutgoingQuery{}); got.Tracing != apitypes.OutgoingTracingOff || got.CountedSince != nil || len(got.Hosts) != 0 {
		t.Errorf("before any trace = %+v", got)
	}

	// The hour before this one, so every point is in the past.
	base := time.Now().UTC().Truncate(time.Hour).Add(-50 * time.Minute)
	col := newCollector()
	first, second := h.sender(web), h.sender(web)
	first.Hosts = []node.OutgoingHost{called("api.pay.example", 100, 0), called("api.shop.example", 7, 0), called("mail.example:8025", 5, 0)}
	second.Hosts = []node.OutgoingHost{called("api.pay.example", 300, 60)}
	stranger := h.sender(web)
	stranger.Service, stranger.Hosts = 999, first.Hosts
	forged := h.sender(api)
	forged.Service, forged.Hosts = first.Service, first.Hosts
	h.outgoingTick(col, base.Add(time.Minute), first, stranger, forged)
	h.outgoingTick(col, base.Add(6*time.Minute), second)

	got := read(OutgoingQuery{})
	if got.Tracing != apitypes.OutgoingTraced || got.CountedSince == nil || !got.CountedSince.Equal(base.Truncate(time.Hour)) || got.ResolutionSeconds != 300 {
		t.Errorf("tracing = %s since %v, points of %d s", got.Tracing, got.CountedSince, got.ResolutionSeconds)
	}
	if got.Totals != (apitypes.OutgoingCounts{Requests: 405, Refused: 60, AvgDurationMS: 30, P95MS: 48.8}) {
		t.Errorf("totals = %+v", got.Totals)
	}
	if len(got.Points) != 2 || !got.Points[0].Time.Equal(base) || got.Points[0].Requests != 105 || got.Points[1].Refused != 60 {
		t.Errorf("points = %+v", got.Points)
	}
	if len(got.Hosts) != 2 || got.Hosts[0].Host != "api.pay.example" || got.Hosts[0].Requests != 400 || got.Hosts[0].PeakPerMinute != 60 || got.Hosts[1].Host != "mail.example:8025" {
		t.Fatalf("hosts = %+v", got.Hosts)
	}
	var line, refused int64
	for i, n := range got.Hosts[0].Line {
		line, refused = line+n, refused+got.Hosts[0].RefusedLine[i]
	}
	if len(got.Hosts[0].Line) > 48 || line != 400 || refused != 60 {
		t.Errorf("line = %v, %v", got.Hosts[0].Line, got.Hosts[0].RefusedLine)
	}

	one := read(OutgoingQuery{Host: "api.pay.example"})
	if one.Totals.Requests != 400 || one.Points[0].Requests != 100 || len(one.Hosts) != 1 || one.OtherHosts != nil ||
		!reflect.DeepEqual(one.Answers, []apitypes.OutgoingAnswer{{Status: 200, Requests: 340}, {Status: 429, Requests: 60}}) ||
		!reflect.DeepEqual(one.Paths, []apitypes.OutgoingPath{{Method: "GET", Path: "/v1/things/:id", Requests: 400, Refused: 60}}) {
		t.Errorf("one host = %+v", one)
	}
	part := read(OutgoingQuery{Since: base.Add(5 * time.Minute), Until: base.Add(10 * time.Minute)})
	if part.Totals.Requests != 300 || len(part.Hosts) != 1 || !reflect.DeepEqual(part.Hosts[0].Line, []int64{300}) || len(part.Points) != 2 {
		t.Errorf("five minutes = %+v", part)
	}
	if week := read(OutgoingQuery{Range: apitypes.TrafficRange7d}); len(week.Points) != 1 || week.Points[0].Requests != 405 {
		t.Errorf("week = %+v", week.Points)
	}
}

// A part that ends where the range starts has nothing, also with a point
// right there.
func TestOutgoingBeforeTheRange(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	sent := h.sender(web)
	sent.Hosts = []node.OutgoingHost{called("api.pay.example", 9, 0)}
	h.outgoingTick(newCollector(), time.Now(), sent)
	start := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Hour)
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE outgoing_stats SET at = ? WHERE res = 3600", start.Unix()); err != nil {
		t.Fatal(err)
	}
	for until, want := range map[time.Time]int64{start: 0, start.Add(time.Hour): 9} {
		got, err := h.c.ServiceOutgoing(h.ctx, testSystem, web, OutgoingQuery{Range: apitypes.TrafficRange30d, Until: until})
		if err != nil || got.Totals.Requests != want || (len(got.Hosts) > 0) != (want > 0) || len(got.Points) != 1 {
			t.Errorf("until %s = %+v, %v; want %d requests", until, got, err, want)
		}
	}
}

// Counts that can't be stored take none of an hour's places, and the next
// server's in the same minute are stored as usual.
func TestOutgoingAfterAFailedWrite(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	svc := h.c.outgoing
	at := time.Now().Truncate(time.Minute).Unix() - statsMinute
	if err := svc.Tick(h.ctx, time.Now(), at); err != nil {
		t.Fatal(err)
	}
	lost, sent := h.sender(web), h.sender(web)
	lost.Hosts = []node.OutgoingHost{called("one.example", 1, 0), called("two.example", 1, 0)}
	ctx, cancel := context.WithCancel(h.ctx)
	if err := svc.Add(ctx, at, false, []node.ReleaseOutgoing{lost}, func(_ int64, host string) bool {
		if host == "two.example" {
			cancel()
		}
		return false
	}); err == nil {
		t.Fatal("stored with its context canceled")
	}
	for i := range node.MaxOutgoingHosts {
		sent.Hosts = append(sent.Hosts, called(fmt.Sprintf("site%d.example", i), 1, 0))
	}
	if err := svc.Add(h.ctx, at, false, []node.ReleaseOutgoing{sent}, func(int64, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	got, err := h.c.ServiceOutgoing(h.ctx, testSystem, web, OutgoingQuery{Range: apitypes.TrafficRange7d})
	if err != nil || len(got.Hosts) != node.MaxOutgoingHosts || got.OtherHosts != nil || len(got.Points) != 1 || got.Points[0].Time.Unix() != at-at%3600 {
		t.Errorf("%d hosts, others %+v, points %+v, %v; want %d by name in this hour", len(got.Hosts), got.OtherHosts, got.Points, err, node.MaxOutgoingHosts)
	}
}

// Who can't see secrets sees none in a host or path, also not one that a
// newer release replaced, and can't check a guess by asking for its host.
func TestOutgoingMasksSecrets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	setTenant := func(tenant string) {
		h.set(web.Env(), web.Service, map[string]string{"TENANT": tenant, "API_HOST": "api.internal.example"}, false)
	}
	setTenant("Acme-Old-Tenant")
	h.deploy(web, "app:1")
	old := h.sender(web)
	setTenant("acme-new-tenant")
	h.deploy(web, "app:2")

	const secret = "acme-old-tenant.crm.example"
	host := called(secret, 9, 0)
	host.Paths[0].Path = "/t/Acme-Old-Tenant/things"
	old.Hosts = []node.OutgoingHost{host, called("api.pay.example", 5, 0), called("api.internal.example:8443", 2, 0)}
	h.outgoingTick(newCollector(), time.Now().UTC().Truncate(time.Hour).Add(-50*time.Minute), old)

	read := func(a Actor, host string) apitypes.ServiceOutgoing {
		t.Helper()
		got, err := h.c.ServiceOutgoing(h.ctx, a, web, OutgoingQuery{Host: host})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	viewer := h.user("viewer@x", apitypes.ScopeRead)
	if got := read(testSystem, ""); got.Hosts[0].Host != secret {
		t.Errorf("who may see it = %+v", got.Hosts)
	}
	all := read(viewer, "")
	if len(all.Hosts) != 3 || strings.Contains(all.Hosts[0].Host, "old-tenant") || all.Hosts[1].Host != "api.pay.example" || strings.Contains(all.Hosts[2].Host, "internal") {
		t.Fatalf("masked = %+v", all.Hosts)
	}
	one := read(viewer, all.Hosts[0].Host)
	if one.Totals.Requests != 9 || len(one.Hosts) != 1 || one.Hosts[0].Host != all.Hosts[0].Host || len(one.Paths) != 1 || strings.Contains(one.Paths[0].Path, "Old-Tenant") {
		t.Errorf("the masked host = %+v", one)
	}
	if guess := read(viewer, secret); guess.Totals.Requests != 0 || len(guess.Hosts) != 0 || len(guess.Paths) != 0 {
		t.Errorf("a guess at it = %+v", guess)
	}
}

// A service has at most 200 hosts by name in an hour, also across a
// restart of the daemon; requests to more are counted together.
func TestOutgoingHostsAnHour(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	base := time.Now().UTC().Truncate(time.Hour).Add(-50 * time.Minute)
	<-h.c.stats.firstTick
	for tick := range 3 {
		sent := h.sender(web)
		for i := range 150 {
			sent.Hosts = append(sent.Hosts, called(fmt.Sprintf("site%d.example", tick*150+i), 2, 0))
		}
		h.c.outgoing = outgoing.New(outgoing.Deps{Store: h.store, Alerts: h.c.alerting, Host: outgoingHost{h.c}}) // as after a restart
		h.outgoingTick(newCollector(), base.Add(time.Duration(tick)*time.Minute), sent)
	}
	got, err := h.c.ServiceOutgoing(h.ctx, testSystem, web, OutgoingQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hosts) != node.MaxOutgoingHosts || got.OtherHosts == nil || got.OtherHosts.Requests != 500 || got.Totals.Requests != 900 {
		t.Errorf("%d hosts, others %+v, %d in all; want %d, 500 and 900", len(got.Hosts), got.OtherHosts, got.Totals.Requests, node.MaxOutgoingHosts)
	}
}

// A service that calls new hosts every hour is read as its 200 busiest and
// the rest together, however many the range has.
func TestOutgoingManyHosts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	web := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(web, "app:1")
	base := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	for hour := range 3 {
		sent := h.sender(web)
		for i := range 150 {
			sent.Hosts = append(sent.Hosts, called(fmt.Sprintf("site%d-%d.example", hour, i), uint64(1+hour), 0))
		}
		h.outgoingTick(newCollector(), base.Add(time.Duration(hour)*time.Hour+time.Minute), sent)
	}
	got, err := h.c.ServiceOutgoing(h.ctx, testSystem, web, OutgoingQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hosts) != 200 || got.Hosts[0].Requests != 3 || got.Totals.Requests != 900 || got.OtherHosts == nil || got.OtherHosts.Requests != 900-150*3-50*2 {
		t.Errorf("%d hosts, the first %+v, others %+v of %d", len(got.Hosts), got.Hosts[0], got.OtherHosts, got.Totals.Requests)
	}
}
