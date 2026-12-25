package core

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/pitr"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// statsTick is the daemon's tick at a time of the test's, after its first.
func (h *harness) statsTick(col *collector, at time.Time) {
	h.t.Helper()
	<-h.c.stats.firstTick
	h.c.statsTick(h.ctx, col, at)
}

func TestSamplerRates(t *testing.T) {
	t.Parallel()
	s := newSampler()
	t0 := time.Date(2031, 1, 1, 10, 0, 0, 0, time.UTC)
	h := node.HostStats{CPUBusy: 1000, CPUTotal: 4000, CPUs: 4, MemoryTotal: 8 << 30, MemoryAvailable: 6 << 30,
		Disks: []node.Disk{{Paths: []string{"/data"}, Total: 100, Used: 40}}}
	if u, ok := s.hostUsage(1, h, t0); ok || u.MemoryUsedBytes != 2<<30 || u.Disks[0].UsedBytes != 40 || u.DiskUsedBytes != 40 || u.DiskTotalBytes != 100 {
		t.Fatalf("first host sample = %+v, %v; want memory and disk but no CPU", u, ok)
	}
	h.CPUBusy, h.CPUTotal = 1300, 5000 // 300 of 1000 ticks busy
	if u, ok := s.hostUsage(1, h, t0.Add(time.Minute)); !ok || u.CPUPercent != 30 {
		t.Fatalf("host cpu = %v, %v", u.CPUPercent, ok)
	}

	c := node.ContainerStats{ID: "c1", Time: t0, CPUUsec: 5e6, Memory: 100 << 20, MemoryLimit: 512 << 20, IORead: 1000, IOWrite: 0}
	if _, ok := s.containerUsage(c); ok {
		t.Fatal("first container sample has a rate")
	}
	s.endRound()
	c.Time, c.CPUUsec, c.IORead, c.IOWrite = t0.Add(time.Minute), 5e6+90e6, 7000, 60000 // 1.5 cores
	u, ok := s.containerUsage(c)
	if !ok || u.CPUPercent != 150 || u.IOReadBytesPerSec != 100 || u.IOWriteBytesPerSec != 1000 || u.MemoryLimitBytes != 512<<20 {
		t.Fatalf("container usage = %+v, %v", u, ok)
	}
	s.endRound()
	// A container missing from a round is forgotten: its next sample
	// starts over instead of spanning the gap.
	s.endRound()
	c.Time = t0.Add(3 * time.Minute)
	if _, ok := s.containerUsage(c); ok {
		t.Fatal("rate across a gap")
	}
	// A restarted container's counters go down: no rate that round.
	s.endRound()
	c.Time, c.CPUUsec = t0.Add(4*time.Minute), 10
	if _, ok := s.containerUsage(c); ok {
		t.Fatal("rate across a counter reset")
	}
}

func (h *harness) serviceID(ref ServiceRef) int64 {
	h.t.Helper()
	ss, err := h.c.serviceFor(h.ctx, testSystem, ref, apitypes.ScopeRead, "testing")
	if err != nil {
		h.t.Fatal(err)
	}
	return ss.svc.ID
}

// activeContainer is the service ID and its active container ID.
func (h *harness) activeContainer(ref ServiceRef) (svcID int64, id string) {
	h.t.Helper()
	svcID = h.serviceID(ref)
	rel, err := h.store.GetActiveRelease(h.ctx, svcID)
	if err != nil {
		h.t.Fatal(err)
	}
	return svcID, rel.ContainerID
}

// The minute tick stores a point per server and service, averages each
// complete 10-minute window into one point, and prunes past retention.
// Times are in the future so the harness's own collector never touches them.
func TestStatsTickStoresDownsamplesAndPrunes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ref := h.service("web", apitypes.CreateServiceRequest{Image: "app:1", MemoryMB: 256})
	h.deploy(ref, "app:1")
	svc, ctr := h.activeContainer(ref)
	local := h.c.localID

	base := time.Date(2031, 1, 1, 10, 0, 0, 0, time.UTC)
	col := newCollector()
	tick := func(i int, at time.Time) {
		// Each minute: half of the host's CPU, half a core and 100 B/s of
		// reads in the container, memory growing by 1 MiB.
		n := uint64(i)
		h.rt.SetHostStats(node.HostStats{CPUs: 4, CPUBusy: 50 * n, CPUTotal: 100 * n, MemoryTotal: 8 << 30, MemoryAvailable: 6 << 30})
		h.rt.SetContainerStats(node.ContainerStats{
			ID: ctr, Time: at, CPUUsec: 30e6 * n, Memory: (100 + n) << 20, MemoryLimit: 256 << 20, IORead: 6000 * n,
		})
		h.statsTick(col, at)
	}
	// A tick is never right on the minute; its point is, or the chart, which
	// steps from minute to minute, would miss it.
	for i := range 11 {
		tick(i, base.Add(time.Duration(i)*time.Minute+7*time.Second))
	}

	points, err := h.store.ListServiceStats(h.ctx, store.ListServiceStatsParams{Res: statsMinute, At: base.Unix(), ServiceID: svc})
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 10 || points[0].At != base.Unix() || points[9].At != base.Add(9*time.Minute).Unix() {
		t.Fatalf("minute points = %+v", points)
	}
	if p := points[0]; p.Cpu != 5000 || p.Memory != 101<<20 || p.IoRead != 100 {
		t.Fatalf("first point = %+v", p)
	}
	ten, _ := h.store.ListServiceStats(h.ctx, store.ListServiceStatsParams{Res: statsTen, At: base.Unix(), ServiceID: svc})
	if len(ten) != 1 || ten[0].At != base.Unix() || ten[0].Cpu != 5000 || ten[0].Memory != (101<<20+110<<20)/2 {
		t.Fatalf("10-minute points = %+v", ten)
	}
	hosts, _ := h.store.ListServerStats(h.ctx, store.ListServerStatsParams{Res: statsTen, At: base.Unix(), ServerID: local})
	if len(hosts) != 1 || hosts[0].Cpu != 5000 || hosts[0].Memory != 2<<30 {
		t.Fatalf("server 10-minute points = %+v", hosts)
	}

	// The tick keeps each service's latest sample, which is served with the
	// service.
	u, ok := col.latest[svc]
	if !ok || u.MemoryBytes != 110<<20 || u.MemoryLimitBytes != 256<<20 || u.CPUPercent != 50 {
		t.Fatalf("latest usage = %+v, %v", u, ok)
	}
	<-h.c.stats.firstTick
	h.c.stats.mu.Lock()
	h.c.stats.service[svc] = u
	h.c.stats.mu.Unlock()
	if got, err := h.c.GetService(h.ctx, testSystem, ref); err != nil || got.Usage == nil || *got.Usage != u {
		t.Fatalf("service usage = %+v, %v", got.Usage, err)
	}

	// A day later the minute points are gone; the 10-minute one stays a
	// week.
	day := base.Add(24*time.Hour + 10*time.Minute)
	tick(11, day)
	if points, _ := h.store.ListServiceStats(h.ctx, store.ListServiceStatsParams{Res: statsMinute, At: 0, ServiceID: svc}); len(points) != 1 || points[0].At != day.Unix()-60 {
		t.Fatalf("minute points after a day: %+v (only the new one should be left)", points)
	}
	if ten, _ := h.store.ListServiceStats(h.ctx, store.ListServiceStatsParams{Res: statsTen, At: 0, ServiceID: svc}); len(ten) == 0 || ten[0].At != base.Unix() {
		t.Fatalf("10-minute points after a day: %+v", ten)
	}
	tick(12, base.Add(7*24*time.Hour+10*time.Minute))
	if ten, _ := h.store.ListServiceStats(h.ctx, store.ListServiceStatsParams{Res: statsTen, At: 0, ServiceID: svc}); len(ten) == 0 || ten[0].At == base.Unix() {
		t.Fatalf("10-minute points after a week: %+v (the first window should be pruned)", ten)
	}
}

// After a tick, each event stream gets the usage it may read: server
// usage only for unlimited admins, an environment's services for whoever
// can see the environment, with the stored point's time.
func TestStatsTickPublishesUsage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ref := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(ref, "app:1")
	_, ctr := h.activeContainer(ref)

	follow := func(a Actor) <-chan LiveEvent {
		stream, err := h.c.Events(h.ctx, a, EventFilter{})
		if err != nil {
			t.Fatal(err)
		}
		ready, out := make(chan struct{}), make(chan LiveEvent, 64)
		ctx, cancel := context.WithCancel(h.ctx)
		t.Cleanup(cancel)
		go func() {
			_ = stream(ctx, func() { close(ready) }, func(evs ...LiveEvent) error {
				for _, ev := range evs {
					out <- ev
				}
				return nil
			})
		}()
		<-ready
		return out
	}
	admin := follow(testSystem)
	reader := follow(Actor{Kind: "token", OrgID: 1, Name: "r", Scope: apitypes.ScopeRead})
	limitedAdmin := follow(Actor{Kind: "token", OrgID: 1, Name: "blog", Scope: apitypes.ScopeAdmin, ProjectID: 99, ProjectName: "blog"})

	base := time.Date(2031, 1, 1, 10, 0, 0, 0, time.UTC)
	col := newCollector()
	for i := range 2 {
		at := base.Add(time.Duration(i) * time.Minute)
		n := uint64(i + 1)
		h.rt.SetHostStats(node.HostStats{CPUs: 4, CPUBusy: 50 * n, CPUTotal: 100 * n, MemoryTotal: 8 << 30, MemoryAvailable: 6 << 30})
		h.rt.SetContainerStats(node.ContainerStats{ID: ctr, Time: at, CPUUsec: 30e6 * n, Memory: 64 << 20})
		h.statsTick(col, at)
	}
	// Every stream sees this, so what came before it has been delivered.
	h.c.bus.publish(busEvent{orgID: 1, projectID: 99, ev: apitypes.Event{Type: apitypes.EventDrift, Message: "end"}})

	// usage collects a stream's usage events from the test's ticks (the
	// harness's own collector may publish too, at real times).
	usage := func(ch <-chan LiveEvent) (hosts, envs []apitypes.Event) {
		for {
			select {
			case ev := <-ch:
				switch {
				case ev.Type == apitypes.EventDrift && ev.Message == "end":
					return hosts, envs
				case ev.Type != apitypes.EventUsage || !ev.Time.Equal(base.Add(time.Minute)):
				case ev.Usage.Host != nil:
					hosts = append(hosts, ev.Event)
				default:
					envs = append(envs, ev.Event)
				}
			case <-time.After(waitLimit):
				t.Fatal("no end event")
			}
		}
	}
	point := base // the second tick stores the minute that started at base
	hosts, envs := usage(admin)
	if len(hosts) != 1 || hosts[0].Usage.Server != h.c.localName() || hosts[0].Usage.Host.CPUPercent != 50 || !hosts[0].Usage.Point.Equal(point) {
		t.Fatalf("admin server usage = %+v", hosts)
	}
	if len(envs) != 1 {
		t.Fatalf("admin environment usage = %+v", envs)
	}
	e := envs[0]
	if e.Project != "shop" || e.Environment != "production" || len(e.Usage.Services) != 1 || e.Usage.Services[0].Service != "web" ||
		e.Usage.Services[0].Usage.CPUPercent != 50 || e.Usage.Host != nil || !e.Usage.Point.Equal(point) {
		t.Fatalf("environment usage = %+v %+v", e, e.Usage)
	}
	if hosts, envs := usage(reader); len(hosts) != 0 || len(envs) != 1 {
		t.Fatalf("read token: %d server, %d environment usage events; want 0 and 1", len(hosts), len(envs))
	}
	if hosts, envs := usage(limitedAdmin); len(hosts) != 0 || len(envs) != 0 {
		t.Fatalf("other project's admin token: %d server, %d environment usage events; want none", len(hosts), len(envs))
	}
}

// The server list carries each server's latest sample for admins only;
// the server page lists the services placed there with their usage.
func TestServerUsageInListAndDetail(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ref := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.service("idle", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(ref, "app:1")
	host := apitypes.ServerUsage{CPUs: 4, MemoryTotalBytes: 8 << 30}
	svc := apitypes.ServiceUsage{MemoryBytes: 64 << 20}
	<-h.c.stats.firstTick // the start-up sample would replace what's set below
	h.c.stats.mu.Lock()
	h.c.stats.server[h.c.localID] = host
	h.c.stats.service[h.serviceID(ref)] = svc
	h.c.stats.mu.Unlock()

	if list, err := h.c.ListServers(h.ctx, testSystem); err != nil || list[0].Usage == nil || list[0].Usage.CPUs != 4 {
		t.Fatalf("admin list = %+v, %v", list, err)
	}
	d, err := h.c.GetServer(h.ctx, testSystem, h.c.localName())
	if err != nil || d.Server.Usage == nil || len(d.Services) != 2 {
		t.Fatalf("detail = %+v, %v", d, err)
	}
	if s := d.Services[0]; s.Name != "web" || s.Project != "shop" || s.Usage == nil || *s.Usage != svc || s.ActiveRelease == nil || s.EffectiveMemoryMB == 0 {
		t.Fatalf("first service = %+v; want web with its usage", s)
	}
	if s := d.Services[1]; s.Name != "idle" || s.Usage != nil || s.ActiveRelease != nil {
		t.Fatalf("second service = %+v; want idle without usage", s)
	}
}

func TestServiceStatsHistory(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ref := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	svc := h.serviceID(ref)
	now := time.Now().Truncate(time.Minute)
	for i := range 3 {
		if err := h.store.AddServiceStats(h.ctx, store.AddServiceStatsParams{
			Res: statsMinute, At: now.Add(time.Duration(i-3) * time.Minute).Unix(), ServiceID: svc, Cpu: 1234, Memory: 42,
		}); err != nil {
			t.Fatal(err)
		}
	}
	st, err := h.c.ServiceStats(h.ctx, Actor{Kind: "token", OrgID: 1, Name: "r", Scope: apitypes.ScopeRead}, ref, "")
	if err != nil || st.Range != apitypes.Range1h || st.ResolutionSeconds != 60 || len(st.Points) != 3 || st.Points[0].CPUPercent != 12.34 {
		t.Fatalf("stats = %+v, %v", st, err)
	}
	if _, err := h.c.ServiceStats(h.ctx, testSystem, ref, "2d"); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("bad range: %v", err)
	}
	other := Actor{Kind: "token", OrgID: 1, Name: "blog", Scope: apitypes.ScopeAdmin, ProjectID: 99, ProjectName: "blog"}
	if _, err := h.c.ServiceStats(h.ctx, other, ref, ""); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("other project's token: %v", err)
	}
}

// Live sampling runs only while someone watches and stops when the last
// watcher leaves.
func TestLiveStatsStopWhenUnwatched(t *testing.T) {
	old := liveInterval
	liveInterval = 10 * time.Millisecond
	t.Cleanup(func() { liveInterval = old })
	h := newHarness(t)
	ref := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(ref, "app:1")

	stream, err := h.c.ServiceStatsLive(h.ctx, testSystem, ref)
	if err != nil {
		t.Fatal(err)
	}
	host, err := h.c.ServerStatsLive(h.ctx, testSystem, h.c.localName())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(h.ctx)
	samples := make(chan apitypes.ServiceUsage, 100)
	hostSamples := make(chan apitypes.ServerUsage, 100)
	done := make(chan struct{}, 2)
	go func() {
		_ = stream(ctx, func() {}, func(us ...apitypes.ServiceUsage) error {
			for _, u := range us {
				samples <- u
			}
			return nil
		})
		done <- struct{}{}
	}()
	go func() {
		_ = host(ctx, func() {}, func(us ...apitypes.ServerUsage) error {
			for _, u := range us {
				hostSamples <- u
			}
			return nil
		})
		done <- struct{}{}
	}()
	for range 2 {
		select {
		case u := <-samples:
			if u.MemoryBytes != 64<<20 {
				t.Fatalf("live sample = %+v", u)
			}
		case <-time.After(waitLimit):
			t.Fatal("no live service samples")
		}
	}
	select {
	case u := <-hostSamples:
		if u.CPUPercent != 25 || u.CPUs != 4 {
			t.Fatalf("live host sample = %+v", u)
		}
	case <-time.After(waitLimit):
		t.Fatal("no live host samples")
	}

	cancel()
	<-done
	<-done
	h.c.stats.mu.Lock()
	running := h.c.stats.stopLive != nil || len(h.c.stats.watchers) != 0
	h.c.stats.mu.Unlock()
	if running {
		t.Fatal("live sampler still registered after the last watcher left")
	}
	before := h.rt.StatsCalls()
	time.Sleep(20 * liveInterval)
	// The minute collector may tick meanwhile (two calls); live sampling
	// would have made dozens.
	if n := h.rt.StatsCalls() - before; n > 2 {
		t.Fatalf("%d stats calls after the last watcher left", n)
	}
}

// A server's memory breakdown names app containers after their services,
// with the project's current name, and keeps the container's name for one
// it doesn't know.
func TestMemoryPartsNameApps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ref := h.service("web", apitypes.CreateServiceRequest{Image: "app:1"})
	h.deploy(ref, "app:1")
	svc := strconv.FormatInt(h.serviceID(ref), 10)
	before, _ := h.c.GetProject(h.ctx, testSystem, "shop")
	if _, err := h.c.RenameProject(h.ctx, testSystem, "shop", apitypes.RenameProjectRequest{ID: before.ID, Name: "storefront"}); err != nil {
		t.Fatal(err)
	}
	parts := []node.MemoryPart{
		{Group: node.MemoryApps, Name: "shop-production-web-1", Service: svc, Bytes: 48 << 20},
		{Group: node.MemoryApps, Name: "gone-1", Service: "999", Bytes: 8 << 20},
		{Group: node.MemoryPlatform, Name: "BuildKit", Bytes: 300 << 20},
	}
	base := time.Date(2031, 1, 1, 10, 0, 0, 0, time.UTC)
	col := newCollector()
	for i := range 2 { // the first sample has no CPU use and isn't kept
		n := uint64(i)
		h.rt.SetHostStats(node.HostStats{CPUs: 4, CPUBusy: 50 * n, CPUTotal: 100 * n, MemoryTotal: 8 << 30, MemoryAvailable: 6 << 30, MemoryParts: parts})
		h.statsTick(col, base.Add(time.Duration(i)*time.Minute))
	}
	u, ok := h.c.stats.serverUsage(h.c.localID)
	want := []apitypes.MemoryPart{
		{ID: "shop-production-web-1", Group: apitypes.MemoryApps, Name: "web", Environment: "storefront/production", Org: "test", Bytes: 48 << 20},
		{ID: "gone-1", Group: apitypes.MemoryApps, Name: "gone-1", Bytes: 8 << 20},
		{ID: "BuildKit", Group: apitypes.MemoryPlatform, Name: "BuildKit", Bytes: 300 << 20},
	}
	if !ok || !slices.Equal(u.MemoryParts, want) {
		t.Fatalf("parts = %+v, want %+v", u.MemoryParts, want)
	}
}

// Parts that share a service, project and environment name differ by ID,
// and by the organization's current slug or the backup mark.
func TestMemoryPartsWithTheSameNames(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other, err := createOrgTx(h.ctx, h.store.Queries, "other", "other")
	if err != nil {
		t.Fatal(err)
	}
	ref := ServiceRef{"shop", "production", "db"}
	theirs := System.InOrg(other.ID)
	var parts []node.MemoryPart
	for _, a := range []Actor{testSystem, theirs} {
		if _, err := h.c.CreateProject(h.ctx, a, apitypes.CreateProjectRequest{Name: ref.Project}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.c.CreateService(h.ctx, a, ref.Env(), apitypes.CreateServiceRequest{Name: ref.Service, Image: "db:1"}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.c.DeployImage(h.ctx, a, ref, apitypes.DeployImageRequest{Image: "db:1"}); err != nil {
			t.Fatal(err)
		}
		ss, err := h.c.loadService(h.ctx, a.OrgID, ref)
		if err != nil {
			t.Fatal(err)
		}
		h.until("the release is active", func() bool {
			rows, err := h.store.ListStatsNames(h.ctx)
			return err == nil && slices.ContainsFunc(rows, func(r store.ListStatsNamesRow) bool { return r.ID == ss.svc.ID })
		})
		id := strconv.FormatInt(ss.svc.ID, 10)
		parts = append(parts,
			node.MemoryPart{Group: node.MemoryApps, Name: ss.public().Container(1), Service: id, Bytes: 48 << 20},
			node.MemoryPart{Group: node.MemoryApps, Name: pitr.ArchiverName(ss.public()), Service: id, Bytes: 8 << 20})
	}
	<-h.c.stats.firstTick
	col := newCollector()
	expect := func(want ...string) {
		t.Helper()
		h.statsTick(col, time.Now())
		var got []string
		ids := map[string]bool{}
		for _, p := range h.c.memoryParts(parts) {
			ids[p.ID] = true
			got = append(got, fmt.Sprintf("%s/%s/%s backup=%t", p.Org, p.Environment, p.Name, p.Backup))
		}
		if !slices.Equal(got, want) || len(ids) != len(parts) {
			t.Fatalf("parts = %q with %d IDs, want %q", got, len(ids), want)
		}
	}
	expect("test/shop/production/db backup=false", "test/shop/production/db backup=true",
		"other/shop/production/db backup=false", "other/shop/production/db backup=true")
	if _, err := h.c.RenameOrg(h.ctx, theirs, apitypes.UpdateOrgRequest{Slug: "globex"}); err != nil {
		t.Fatal(err)
	}
	expect("test/shop/production/db backup=false", "test/shop/production/db backup=true",
		"globex/shop/production/db backup=false", "globex/shop/production/db backup=true")
}
