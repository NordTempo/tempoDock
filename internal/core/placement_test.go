package core

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/node/remote"
	"github.com/NordTempo/tempoDock/internal/store"
)

const gib = int64(1) << 30

func load(id int64, name string, prod, nonProd bool, memGiB, usedGiB int64, projects int) serverLoad {
	return serverLoad{
		server: store.Server{ID: id, Name: name, AcceptsProduction: prod, AcceptsNonProduction: nonProd, MemoryBytes: memGiB * gib},
		online: true, used: usedGiB * gib, projects: projects,
	}
}

func TestPickServer(t *testing.T) {
	prod, nonProd := apitypes.KindProduction, apitypes.KindNonProduction
	disabled := func(l serverLoad) serverLoad { l.server.DisabledForPlacement = true; return l }
	offline := func(l serverLoad) serverLoad { l.online = false; return l }
	cases := []struct {
		name  string
		kind  apitypes.EnvironmentKind
		loads []serverLoad
		want  string
		code  apitypes.ErrorCode
		msg   []string
	}{
		{"the smallest share in use, not the most free", prod, []serverLoad{
			load(1, "big", true, false, 32, 20, 1), load(2, "small", true, false, 8, 1, 3),
		}, "small", "", nil},
		{"tie goes to fewer projects", nonProd, []serverLoad{
			load(1, "a", false, true, 8, 2, 3), load(2, "b", false, true, 8, 2, 1),
		}, "b", "", nil},
		{"full tie goes to the oldest server", nonProd, []serverLoad{
			load(2, "b", false, true, 8, 0, 0), load(1, "a", false, true, 8, 0, 0),
		}, "a", "", nil},
		{"only servers accepting the kind", nonProd, []serverLoad{
			load(1, "prod", true, false, 64, 0, 0), load(2, "lab", false, true, 4, 3, 9),
		}, "lab", "", nil},
		{"offline and disabled servers are skipped", prod, []serverLoad{
			offline(load(1, "a", true, true, 64, 0, 0)), disabled(load(2, "b", true, true, 64, 0, 0)), load(3, "c", true, true, 2, 1, 0),
		}, "c", "", nil},
		{"unknown memory only wins alone", prod, []serverLoad{
			load(1, "new", true, false, 0, 0, 0), load(2, "known", true, false, 4, 3, 2),
		}, "known", "", nil},
		{"a full server still takes one alone", prod, []serverLoad{load(1, "a", true, false, 2, 5, 1)}, "a", "", nil},
		{"nobody accepts the kind", nonProd, []serverLoad{load(1, "a", true, false, 8, 0, 0)}, "",
			apitypes.CodeConflict, []string{"no server accepts non-production", "a platform operator"}},
		{"accepting server offline", nonProd, []serverLoad{
			load(1, "a", true, false, 8, 0, 0), offline(load(2, "lab", false, true, 8, 0, 0)), disabled(load(3, "lab2", false, true, 8, 0, 0)),
		}, "", apitypes.CodeServerOffline, []string{"1 server offline, 1 server disabled for placement"}},
		{"accepting server disabled", prod, []serverLoad{disabled(load(1, "a", true, false, 8, 0, 0))}, "",
			apitypes.CodeConflict, []string{"(1 server disabled for placement)"}},
		{"no servers", prod, nil, "", apitypes.CodeConflict, []string{"no server accepts production"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pickServer(tc.kind, tc.loads)
			if tc.code != "" {
				if CodeOf(err) != tc.code {
					t.Fatalf("err = %v (%s), want code %s", err, CodeOf(err), tc.code)
				}
				for _, m := range tc.msg {
					if !strings.Contains(err.Error(), m) {
						t.Errorf("error %q doesn't mention %q", err, m)
					}
				}
				return
			}
			if err != nil || got.server.Name != tc.want {
				t.Fatalf("picked %q, %v; want %q", got.server.Name, err, tc.want)
			}
		})
	}
}

// A call that panics ends alone: fanOut returns, and the other servers'
// results are there. Unrecovered, the panic would end the process.
func TestFanOutOutlivesAPanic(t *testing.T) {
	got := make([]bool, 3)
	fanOut(context.Background(), len(got), time.Minute, func(_ context.Context, i int) {
		if i == 1 {
			panic("a reply this server's call can't read")
		}
		got[i] = true
	})
	if !got[0] || got[1] || !got[2] {
		t.Fatalf("results = %v, want the first and the last server's", got)
	}
}

// One server that doesn't answer costs fanOut its timeout and holds up no
// other server's call.
func TestFanOutIsolatesHungServers(t *testing.T) {
	var fast atomic.Int64
	start := time.Now()
	fanOut(context.Background(), 3, 100*time.Millisecond, func(ctx context.Context, i int) {
		if i == 0 {
			<-ctx.Done() // hung
			return
		}
		fast.Store(int64(time.Since(start)))
	})
	if d := time.Since(start); d < 100*time.Millisecond || d > 5*time.Second {
		t.Fatalf("fanOut took %v", d)
	}
	if d := time.Duration(fast.Load()); d == 0 || d >= 100*time.Millisecond {
		t.Fatalf("the other servers answered after %v", d)
	}
}

// pool is a harness with several servers: the local one plus fake remote
// ones that tests can take offline.
type pool struct {
	*harness
	ids   map[string]int64
	nodes *fakeNodes
	rts   map[int64]*fake.Runtime
}

type poolServer struct {
	name          string
	prod, nonProd bool
	memGiB        int64
}

// newPool starts a control plane whose local server is local, plus remotes.
func newPool(t *testing.T, local poolServer, remotes ...poolServer) *pool {
	h := newHarness(t)
	p := &pool{harness: h, ids: map[string]int64{}, nodes: newFakeNodes(), rts: map[int64]*fake.Runtime{}}
	// The local server reports its memory through the runtime; make the
	// collector agree with what the test sets.
	h.rt.SetHostStats(node.HostStats{CPUs: 4, MemoryTotal: uint64(local.memGiB * gib)})
	p.ids[local.name] = h.c.localID
	p.configure(h.c.localID, local)
	for _, s := range remotes {
		srv, err := h.store.CreateServer(h.ctx, store.CreateServerParams{Name: s.name})
		if err != nil {
			t.Fatal(err)
		}
		p.ids[s.name] = srv.ID
		rt := fake.New()
		rt.SetHostStats(node.HostStats{CPUs: 4, MemoryTotal: uint64(s.memGiB * gib)})
		p.rts[srv.ID] = rt
		p.nodes.add(srv.ID, rt, remote.Hello{Protocol: remote.Protocol, Ingress: remote.IngressDirect})
		p.configure(srv.ID, s)
	}
	h.nodes = p.nodes
	h.restart()
	// Each remote server's watcher subscribes to its events in its own
	// goroutine: wait for them, or an event a test emits right away (a
	// node's wake request) is lost on a slow runner.
	for name, id := range p.ids {
		if rt := p.rts[id]; rt != nil {
			eventually(t, name+"'s events followed", func() bool { return rt.Subscribers() > 0 })
		}
	}
	return p
}

func (p *pool) configure(id int64, s poolServer) {
	p.t.Helper()
	if _, err := p.store.UpdateServerPlacement(p.ctx, store.UpdateServerPlacementParams{AcceptsProduction: s.prod, AcceptsNonProduction: s.nonProd, ID: id}); err != nil {
		p.t.Fatal(err)
	}
	if err := p.store.SetServerMemory(p.ctx, store.SetServerMemoryParams{MemoryBytes: s.memGiB * gib, ID: id, MemoryBytes_2: s.memGiB * gib}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pool) setOffline(name string, off bool) { p.nodes.setOffline(p.ids[name], off) }

func (p *pool) project(name string) {
	p.t.Helper()
	if _, err := p.c.CreateProject(p.ctx, testSystem, apitypes.CreateProjectRequest{Name: name}); err != nil {
		p.t.Fatal(err)
	}
}

// env creates an environment, on any server unless runsOn said where, and
// returns the server it was placed on.
func (p *pool) env(project, name string, kind apitypes.EnvironmentKind) (string, error) {
	p.t.Helper()
	if _, err := definedEnvironment(p.ctx, p.store.Queries, testSystem.OrgID, name); err != nil {
		p.runsOn(name)
	}
	e, err := p.c.CreateEnvironment(p.ctx, testSystem, project, apitypes.CreateEnvironmentRequest{Name: name, Kind: kind})
	return e.Server, err
}

func (p *pool) mustEnv(project, name string, kind apitypes.EnvironmentKind, want string) {
	p.t.Helper()
	got, err := p.env(project, name, kind)
	if err != nil || got != want {
		p.t.Fatalf("%s/%s placed on %q, %v; want %q", project, name, got, err, want)
	}
}

func (p *pool) server(project, env string) string {
	p.t.Helper()
	e, err := p.c.GetEnvironment(p.ctx, testSystem, EnvRef{project, env})
	if err != nil {
		p.t.Fatal(err)
	}
	return e.Server
}

func TestPlacementKeepsProjectsTogether(t *testing.T) {
	p := newPool(t,
		poolServer{"cp", true, false, 8},
		poolServer{"vps2", true, false, 16},
		poolServer{"homelab", false, true, 32},
		poolServer{"lab2", false, true, 32},
	)
	cpName := p.c.localName()

	// A project's production environment goes where there is most room.
	p.project("shop")
	if got := p.server("shop", "production"); got != "vps2" {
		t.Fatalf("shop/production on %s, want vps2", got)
	}
	// Its first non-production environment picks a server; the tie
	// between the two labs goes to the older one, and the rest follow.
	p.mustEnv("shop", "staging", "", "homelab")
	p.mustEnv("shop", "dev", apitypes.KindNonProduction, "homelab")
	// An explicit production kind follows the project's production.
	p.mustEnv("shop", "prod-eu", apitypes.KindProduction, "vps2")
	if e, _ := p.c.GetEnvironment(p.ctx, testSystem, EnvRef{"shop", "prod-eu"}); e.Kind != apitypes.KindProduction {
		t.Fatalf("prod-eu kind = %s", e.Kind)
	}
	if e, _ := p.c.GetEnvironment(p.ctx, testSystem, EnvRef{"shop", "dev"}); e.Kind != apitypes.KindNonProduction {
		t.Fatalf("dev kind = %s", e.Kind)
	}

	// Reserve 12 GiB on vps2: the next project's production fits better
	// on the control plane's server (8 free vs 4 free).
	if _, err := p.c.CreateService(p.ctx, testSystem, EnvRef{"shop", "production"}, apitypes.CreateServiceRequest{Name: "db", Image: "postgres:17", MemoryMB: 12 << 10}); err != nil {
		t.Fatal(err)
	}
	p.project("blog")
	if got := p.server("blog", "production"); got != cpName {
		t.Fatalf("blog/production on %s, want %s", got, cpName)
	}
	// Equal free memory on the labs: the one with fewer projects wins.
	p.mustEnv("blog", "staging", "", "lab2")

	// Placements stick even when the server stops taking new ones.
	if _, err := p.c.UpdateServer(p.ctx, testSystem, "homelab", apitypes.UpdateServerRequest{DisabledForPlacement: new(true)}); err != nil {
		t.Fatal(err)
	}
	p.mustEnv("shop", "preview", "", "homelab")

	// New projects can't go anywhere for non-production now: one lab is
	// disabled, the other offline.
	p.setOffline("lab2", true)
	p.project("wiki")
	_, err := p.env("wiki", "staging", "")
	if CodeOf(err) != apitypes.CodeServerOffline || !strings.Contains(err.Error(), "1 server offline, 1 server disabled for placement") {
		t.Fatalf("placing with no eligible server: %v", err)
	}
	// The failed placement left nothing behind.
	if pls, _ := p.c.ListPlacements(p.ctx, testSystem, "wiki"); len(pls) != 1 || pls[0].Kind != apitypes.KindProduction {
		t.Fatalf("wiki placements = %+v", pls)
	}
	p.setOffline("lab2", false)
	p.mustEnv("wiki", "staging", "", "lab2")

	// The server list reports load and placements.
	servers, err := p.c.ListServers(p.ctx, testSystem)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		if s.Name == "vps2" && (s.Projects != 1 || s.Environments != 2 || s.MemoryBytes != 16*gib || s.Status != "online") {
			t.Errorf("vps2 = %+v", s)
		}
	}
	d, err := p.c.GetServer(p.ctx, testSystem, "homelab")
	if err != nil || len(d.Placements) != 1 || d.Placements[0].Project != "shop" || strings.Join(d.Placements[0].Environments, ",") != "dev,preview,staging" {
		t.Fatalf("homelab detail = %+v, %v", d, err)
	}
}

// A server's counts are of what is live on it: not closed previews
// (archived environments), a project with nothing else there, or archived
// projects.
func TestServerCountsLeaveOutArchived(t *testing.T) {
	p := newPool(t,
		poolServer{"cp", true, false, 8},
		poolServer{"lab", false, true, 16},
	)
	for _, name := range []string{"shop", "blog", "wiki"} {
		p.project(name)
	}
	p.mustEnv("shop", "staging", "", "lab")
	p.mustEnv("shop", "pr-1", "", "lab")
	p.mustEnv("blog", "pr-2", "", "lab")
	p.mustEnv("wiki", "staging", "", "lab")
	cpName := p.c.localName()
	counts := func(server string, projects, environments int) {
		t.Helper()
		d, err := p.c.GetServer(p.ctx, testSystem, server)
		if err != nil || d.Server.Projects != projects || d.Server.Environments != environments {
			t.Fatalf("%s has %d environments of %d projects, %v; want %d of %d", server, d.Server.Environments, d.Server.Projects, err, environments, projects)
		}
	}
	counts("lab", 3, 4)
	counts(cpName, 3, 3)

	for _, ref := range []EnvRef{{"shop", "pr-1"}, {"blog", "pr-2"}} {
		es, err := p.c.loadEnv(p.ctx, testSystem.OrgID, ref)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.store.ArchiveEnvironment(p.ctx, store.ArchiveEnvironmentParams{ArchivedAt: new(now()), Name: ref.Environment + "~1", ID: es.env.ID}); err != nil {
			t.Fatal(err)
		}
	}
	counts("lab", 2, 2)
	if _, err := p.c.ArchiveProject(p.ctx, testSystem, "wiki"); err != nil {
		t.Fatal(err)
	}
	counts("lab", 1, 1)
	counts(cpName, 2, 2)
}

// The limits a server shows are those of the services that run: deployed,
// not stopped and not asleep.
func TestServerRunningLimits(t *testing.T) {
	h := newHarness(t)
	db, _ := h.sleepEnv() // db and web run in staging, api was never deployed
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.CreateServiceRequest{Name: "worker", MemoryMB: 300}); err != nil {
		t.Fatal(err)
	}
	h.deploy(ServiceRef{"shop", "staging", "worker"}, "app:1")
	limit := h.c.cfg.Defaults.MemoryMB
	want := func(when string, services, mb int) {
		t.Helper()
		all, err := h.c.ListServers(h.ctx, testSystem)
		if err != nil || len(all) != 1 || all[0].RunningServices != services || all[0].RunningLimitBytes != int64(mb)<<20 {
			t.Fatalf("%s: %+v, %v; want %d services with %d MB", when, all, err, services, mb)
		}
	}
	want("deployed", 3, 2*limit+300)
	if _, err := h.c.StopService(h.ctx, testSystem, db); err != nil {
		t.Fatal(err)
	}
	want("db stopped", 2, limit+300)
	if _, err := h.c.SleepEnvironment(h.ctx, testSystem, EnvRef{"shop", "staging"}); err != nil {
		t.Fatal(err)
	}
	want("asleep", 0, 0)
}

// An offline server's last sample isn't shown as its use now.
func TestOfflineServerHasNoUsage(t *testing.T) {
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"lab", false, true, 16})
	<-p.c.stats.firstTick
	p.c.stats.mu.Lock()
	p.c.stats.server[p.ids["lab"]] = apitypes.ServerUsage{MemoryUsedBytes: gib, MemoryTotalBytes: 16 * gib}
	p.c.stats.mu.Unlock()
	for _, offline := range []bool{false, true} {
		p.setOffline("lab", offline)
		d, err := p.c.GetServer(p.ctx, testSystem, "lab")
		if err != nil || (d.Server.Usage == nil) != offline {
			t.Fatalf("offline %t: usage = %+v, %v", offline, d.Server.Usage, err)
		}
	}
}

// setServer says an environment is on a server, without moving it.
func (p *pool) setServer(project, env, server string) {
	p.t.Helper()
	es, err := p.c.loadEnv(p.ctx, 1, EnvRef{project, env})
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.store.DB.ExecContext(p.ctx, "UPDATE environments SET server_id = ? WHERE id = ?", p.ids[server], es.env.ID); err != nil {
		p.t.Fatal(err)
	}
}

// pin puts a pin from before organizations said where environments run.
func (p *pool) pin(project string, kind apitypes.EnvironmentKind, server string) {
	p.t.Helper()
	pr, err := p.c.loadProject(p.ctx, 1, project)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.store.UpsertPlacement(p.ctx, store.UpsertPlacementParams{ProjectID: pr.ID, Kind: string(kind), ServerID: p.ids[server], Pinned: true}); err != nil {
		p.t.Fatal(err)
	}
}

// An old pin still says where a kind's new environments go, until an
// operator ends it. What it put there stays.
func TestUnpinPlacement(t *testing.T) {
	p := newPool(t, poolServer{"cp", true, true, 64}, poolServer{"lab", false, true, 16})
	cp := p.ids2name("cp")
	p.runsOn("staging", cp)
	for _, project := range []string{"shop", "blog"} {
		p.project(project)
		p.pin(project, apitypes.KindNonProduction, "lab")
	}
	p.mustEnv("shop", "staging", "", "lab")

	admin := p.token(testSystem, apitypes.CreateTokenRequest{Name: "admin", Scope: apitypes.ScopeAdmin})
	if err := p.c.UnpinPlacement(p.ctx, admin, "shop", apitypes.KindNonProduction); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a non-operator unpinned: %v", err)
	}
	for _, project := range []string{"shop", "blog"} {
		if err := p.c.UnpinPlacement(p.ctx, testSystem, project, apitypes.KindNonProduction); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.c.UnpinPlacement(p.ctx, testSystem, "shop", apitypes.KindNonProduction); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("unpinned twice: %v", err)
	}
	if got := p.server("shop", "staging"); got != "lab" {
		t.Errorf("shop/staging moved to %s", got)
	}
	p.mustEnv("blog", "staging", "", cp)
	p.runsOn("dev")
	p.project("wiki")
	p.pin("wiki", apitypes.KindNonProduction, "lab")
	if err := p.c.UnpinPlacement(p.ctx, testSystem, "wiki", apitypes.KindNonProduction); err != nil {
		t.Fatal(err)
	}
	p.mustEnv("wiki", "dev", "", cp) // the pin left nothing behind
}

// ids2name returns the server's real name (the local one is named after
// the host).
func (p *pool) ids2name(name string) string {
	srv, err := p.store.GetServer(p.ctx, p.ids[name])
	if err != nil {
		p.t.Fatal(err)
	}
	return srv.Name
}

func TestUpdateServerNeedsUnlimitedAdmin(t *testing.T) {
	h := newHarness(t)
	name := h.c.localName()
	for _, a := range []Actor{
		{Kind: "token", OrgID: 1, Name: "ci", Scope: apitypes.ScopeDeploy},
		{Kind: "token", OrgID: 1, Name: "ops", Scope: apitypes.ScopeAdmin, ProjectID: 1, ProjectName: "shop"},
	} {
		if _, err := h.c.UpdateServer(h.ctx, a, name, apitypes.UpdateServerRequest{AcceptsProduction: new(false)}); CodeOf(err) != apitypes.CodeForbidden {
			t.Errorf("%s: %v", a, err)
		}
		if _, err := h.c.GetServer(h.ctx, a, name); CodeOf(err) != apitypes.CodeForbidden {
			t.Errorf("%s: %v", a, err)
		}
		if _, err := h.c.ServerStats(h.ctx, a, name, apitypes.Range1h); CodeOf(err) != apitypes.CodeForbidden {
			t.Errorf("%s: %v", a, err)
		}
	}
	s, err := h.c.UpdateServer(h.ctx, testSystem, name, apitypes.UpdateServerRequest{AcceptsNonProduction: new(false), DisabledForPlacement: new(true)})
	if err != nil || !s.AcceptsProduction || s.AcceptsNonProduction || !s.DisabledForPlacement {
		t.Fatalf("update = %+v, %v", s, err)
	}
	// The new local server accepted both kinds before.
	audit, _ := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "server.update", Limit: 1, Platform: true})
	if len(audit) != 1 || !strings.Contains(audit[0].Summary, "no longer accepts non-production, disabled for new placements") {
		t.Fatalf("audit = %+v", audit)
	}
}

func TestServerShellStartsOff(t *testing.T) {
	h := newHarness(t)
	name := h.c.localName()
	if s, err := h.c.GetServer(h.ctx, testSystem, name); err != nil || s.Server.Shell {
		t.Fatalf("new server = %+v, %v; want the shell off", s.Server, err)
	}
	s, err := h.c.UpdateServer(h.ctx, testSystem, name, apitypes.UpdateServerRequest{Shell: new(true)})
	if err != nil || !s.Shell {
		t.Fatalf("update = %+v, %v", s, err)
	}
	audit, _ := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "server.update", Limit: 1, Platform: true})
	if len(audit) != 1 || !strings.Contains(audit[0].Summary, "lets operators open a root shell") {
		t.Fatalf("audit = %+v", audit)
	}
}

// Changes of one server made at the same time all stay: a shell turned off
// beside an update or a drain stays off.
func TestServerUpdatesKeepEachOther(t *testing.T) {
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"lab", true, true, 8})
	update := func(req apitypes.UpdateServerRequest) error {
		_, err := p.c.UpdateServer(p.ctx, testSystem, "lab", req)
		return err
	}
	on := apitypes.UpdateServerRequest{Shell: new(true), AcceptsProduction: new(true), AcceptsNonProduction: new(true), DisabledForPlacement: new(false)}
	off := apitypes.UpdateServerRequest{Shell: new(false), AcceptsProduction: new(false)}
	for i := range 20 {
		if err := update(on); err != nil {
			t.Fatal(err)
		}
		drains := i%2 == 1
		var g errgroup.Group
		g.Go(func() error { return update(off) })
		g.Go(func() error {
			if !drains {
				return update(apitypes.UpdateServerRequest{AcceptsNonProduction: new(false)})
			}
			_, err := p.c.DrainServer(p.ctx, testSystem, "lab", apitypes.DrainServerRequest{})
			return err
		})
		if err := g.Wait(); err != nil {
			t.Fatal(err)
		}
		if drains {
			p.waitDrain("lab")
		}
		srv, err := p.store.GetServer(p.ctx, p.ids["lab"])
		if err != nil || srv.Shell || srv.AcceptsProduction || srv.AcceptsNonProduction != drains || srv.DisabledForPlacement != drains {
			t.Fatalf("round %d (drain %v): shell %v, production %v, non-production %v, disabled %v, %v", i, drains, srv.Shell, srv.AcceptsProduction, srv.AcceptsNonProduction, srv.DisabledForPlacement, err)
		}
	}
}

func TestChooseServer(t *testing.T) {
	p := newPool(t,
		poolServer{"cp", true, false, 8},
		poolServer{"lab", false, true, 16},
		poolServer{"lab2", false, true, 8},
		poolServer{"off", false, true, 64},
	)
	p.setOffline("off", true)
	p.project("shop")
	p.define("load", "staging-2", "demo", "x", "by-login", "no-factor", "with-factor")
	create := func(a Actor, name, server string) (string, error) {
		e, err := p.c.CreateEnvironment(p.ctx, a, "shop", apitypes.CreateEnvironmentRequest{Name: name, Server: server})
		return e.Server, err
	}

	// The first non-production environment goes where the operator says,
	// and the next one follows it there.
	if got, err := create(testSystem, "staging", "lab2"); err != nil || got != "lab2" {
		t.Fatalf("staging on %q, %v; want lab2", got, err)
	}
	p.mustEnv("shop", "dev", "", "lab2")
	// A later choice places only that environment.
	if got, err := create(testSystem, "load", "lab"); err != nil || got != "lab" {
		t.Fatalf("load on %q, %v; want lab", got, err)
	}
	p.mustEnv("shop", "qa", "", "lab2")
	res, err := p.c.CloneEnvironment(p.ctx, testSystem, EnvRef{"shop", "staging"}, apitypes.CloneEnvironmentRequest{Name: "staging-2", Server: "lab"})
	if err != nil || res.Environment.Server != "lab" {
		t.Fatalf("clone on %q, %v; want lab", res.Environment.Server, err)
	}

	// The project's own server is fine even once it stops taking new ones.
	if _, err := p.c.UpdateServer(p.ctx, testSystem, "lab2", apitypes.UpdateServerRequest{DisabledForPlacement: new(true)}); err != nil {
		t.Fatal(err)
	}
	if got, err := create(testSystem, "demo", "lab2"); err != nil || got != "lab2" {
		t.Fatalf("demo on %q, %v; want lab2", got, err)
	}

	cases := []struct {
		name, server string
		actor        Actor
		code         apitypes.ErrorCode
	}{
		{"unknown server", "nope", testSystem, apitypes.CodeNotFound},
		{"doesn't accept the kind", p.ids2name("cp"), testSystem, apitypes.CodeValidation},
		{"offline", "off", testSystem, apitypes.CodeServerOffline},
		{"org admin", "lab", Actor{Kind: "user", OrgID: 1, Name: "admin", Scope: apitypes.ScopeAdmin}, apitypes.CodeForbidden},
		{"platform viewer", "lab", Actor{Kind: "user", OrgID: 1, Name: "viewer", Scope: apitypes.ScopeAdmin, Platform: apitypes.PlatformViewer}, apitypes.CodeForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := create(tc.actor, "x", tc.server); CodeOf(err) != tc.code {
				t.Fatalf("err = %v (%s), want %s", err, CodeOf(err), tc.code)
			}
		})
	}
	if _, err := p.c.UpdateServer(p.ctx, testSystem, "lab", apitypes.UpdateServerRequest{DisabledForPlacement: new(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := create(testSystem, "x", "lab"); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("disabled server: %v", err)
	}
	if _, err := p.c.CloneEnvironment(p.ctx, Actor{Kind: "user", OrgID: 1, Name: "admin", Scope: apitypes.ScopeAdmin}, EnvRef{"shop", "staging"}, apitypes.CloneEnvironmentRequest{Name: "x", Server: "lab2"}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("clone by an org admin: %v", err)
	}

	// An operator's org login (`dock login`) may choose: the platform
	// login can't create in an org. Not without a second factor when
	// operators must use one.
	login := Actor{Kind: "token", OrgID: 1, Name: "op", Scope: apitypes.ScopeDeploy, UserID: 1, userPlatform: apitypes.PlatformOperator}
	if got, err := create(login, "by-login", "lab2"); err != nil || got != "" {
		t.Fatalf("org login: on %q, %v; want placed, server name hidden", got, err)
	}
	p.c.operators2FA.Store(true)
	if _, err := create(login, "no-factor", "lab2"); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("org login without a second factor: %v", err)
	}
	login.Factor = factorLogin
	if _, err := create(login, "with-factor", "lab2"); err != nil {
		t.Fatalf("org login with a second factor: %v", err)
	}
}

// Servers are weighed by what they really used over the past week, new
// services by their limit, and a fifth of each stays free.
func TestServersAreWeighedByUse(t *testing.T) {
	p := newPool(t, poolServer{"cp", true, true, 8}, poolServer{"idle", true, true, 8}, poolServer{"busy", true, true, 8})
	old := now().Add(-9 * 24 * time.Hour)
	at := now().Add(-3 * 24 * time.Hour).Unix()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := p.store.DB.ExecContext(p.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	host := func(server string, at, used int64) {
		exec("INSERT OR REPLACE INTO server_stats (res, at, server_id, cpu, memory, disk, load1) VALUES (600, ?, ?, 0, ?, 0, 0)", at, p.ids[server], used)
	}
	used := func(server string) float64 {
		t.Helper()
		loads, _, err := p.c.weighedServers(p.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return float64(loads[loadOf(loads, p.ids[server])].used) / float64(gib)
	}
	p.runsOn("production", "idle")
	p.project("shop")
	svc, err := p.c.CreateService(p.ctx, testSystem, EnvRef{"shop", "production"}, apitypes.CreateServiceRequest{Name: "web", Image: "nginx", MemoryMB: 7 << 10})
	if err != nil {
		t.Fatal(err)
	}

	service := func(id int64, server string, at, used int64) {
		exec("INSERT INTO service_stats (res, at, service_id, server_id, cpu, memory, io_read, io_write) VALUES (600, ?, ?, ?, 0, ?, 0, 0)", at, id, p.ids[server], used)
	}

	// New: its limit counts, less what it already shows.
	host("idle", at, 2*gib)
	service(svc.ID, "idle", at, gib)
	if got := used("idle"); got != 8 {
		t.Fatalf("with a new service idle needs %v GiB, want 2 used + the 6 it may still take", got)
	}
	// With a week behind it, only what it used does: 2 of 8 GiB beats 4.
	exec("UPDATE services SET created_at = ? WHERE id = ?", old, svc.ID)
	host("busy", at, 4*gib)
	host("cp", at, 5*gib)
	if got := used("idle"); got != 2 {
		t.Fatalf("idle needs %v GiB, want the 2 it used", got)
	}
	p.runsOn("staging", "idle", "busy")
	p.project("blog")
	p.mustEnv("blog", "staging", "", "idle")

	// Past four fifths, new environments go elsewhere, the project's own
	// server or not, and back only when every server is that full.
	host("idle", at, 7*gib)
	p.mustEnv("shop", "staging", "", "busy")
	p.runsOn("qa")
	p.mustEnv("blog", "qa", "", "busy")
	host("busy", at, 7*gib+gib/2)
	host("cp", at, 7*gib+gib/2)
	p.mustEnv("shop", "qa", "", "busy")
	p.runsOn("demo", "idle", "busy")
	p.project("wiki")
	p.mustEnv("wiki", "demo", "", "idle")

	// Older than a week no longer counts.
	host("idle", at, gib)
	host("idle", old.Unix(), 8*gib)
	if got := used("idle"); got != 1 {
		t.Fatalf("idle needs %v GiB, want last week's peak forgotten", got)
	}

	// A service's past goes with it: to its new server, also for the time
	// before that joined, and away from the old one.
	host("idle", at, 7*gib)
	blog, err := p.c.CreateService(p.ctx, testSystem, EnvRef{"blog", "staging"}, apitypes.CreateServiceRequest{Name: "web", Image: "nginx"})
	if err != nil {
		t.Fatal(err)
	}
	service(blog.ID, "idle", at, 5*gib)
	exec("DELETE FROM server_stats WHERE server_id = ?", p.ids["cp"])
	host("cp", at+600, gib)
	service(blog.ID, "idle", at+1200, 6*gib)
	exec("UPDATE services SET created_at = ? WHERE id = ?", old, blog.ID)
	exec("UPDATE environments SET server_id = ? WHERE id = (SELECT environment_id FROM services WHERE id = ?)", p.ids["cp"], blog.ID)
	if got := used("idle"); got != 2 {
		t.Errorf("idle needs %v GiB, want the 2 that stayed", got)
	}
	if got := used("cp"); got != 7 {
		t.Errorf("cp needs %v GiB, want its own 1 and the 6 that came", got)
	}

	// The ten minutes it moved in say nothing: part of its memory is in
	// each server's average.
	moved := at + 1800
	for i, server := range []string{"idle", "cp"} {
		exec("INSERT INTO service_stats (res, at, service_id, server_id, cpu, memory, io_read, io_write) VALUES (60, ?, ?, ?, 0, ?, 0, 0)", moved+int64(i)*60, blog.ID, p.ids[server], 6*gib)
		host(server, moved, 4*gib)
	}
	if err := p.store.DownsampleServiceStats(p.ctx, store.DownsampleServiceStatsParams{FromAt: moved, ToAt: moved + 600}); err != nil {
		t.Fatal(err)
	}
	if got := [2]float64{used("idle"), used("cp")}; got != [2]float64{2, 7} {
		t.Errorf("after the move's ten minutes the two need %v GiB, want 2 and 7 still", got)
	}
}
