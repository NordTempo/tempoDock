package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/node"
)

// shareEngine is a Postgres that remembers who may log in where.
type shareEngine struct {
	drillEngine
	mu   sync.Mutex
	plan map[int64][]data.SharedDatabase
	// dropped are the databases it was asked to delete. drop, when set, is
	// called before that.
	dropped []string
	drop    func()
	// restoring are the servers that hold a database a restore fills, and
	// kept the databases that restores replaced. finish, when set, stands
	// in for a restore's last step.
	restoring map[int64]bool
	kept      map[int64][]string
	finish    func(done func()) error
	// holds are what was done with databases that move.
	holds []string
	// readOnly, when set, answers for a hold's ReadOnly.
	readOnly func() (data.Rest, error)
	err      error
	// others is what fails for a database besides those that work.
	others error
}

func (e *shareEngine) Share(_ context.Context, t data.Target, _ data.Credentials, plan []data.SharedDatabase) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return e.err
	}
	e.plan[t.ServiceID] = plan
	return e.others
}

func (e *shareEngine) SharedUsage(_ context.Context, t data.Target, _ data.Credentials) (data.SharedUsage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	usage := data.SharedUsage{Bytes: map[string]int64{}, Open: map[string]int{}}
	for i, d := range e.plan[t.ServiceID] {
		usage.Bytes[d.Name] = int64(i+1) << 20
		for _, l := range d.Logins {
			usage.Open[l.User] = i + 1
		}
	}
	return usage, e.err
}

func (e *shareEngine) DropShared(_ context.Context, t data.Target, _ data.Credentials, database string) error {
	if e.drop != nil {
		e.drop()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err == nil {
		e.dropped = append(e.dropped, database)
		e.plan[t.ServiceID] = slices.DeleteFunc(slices.Clone(e.plan[t.ServiceID]), func(d data.SharedDatabase) bool { return d.Name == database })
	}
	return e.err
}

func (e *shareEngine) BeginRestore(_ context.Context, t data.Target, _ data.Credentials, database data.SharedDatabase) (into, role string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err == nil {
		e.restoring[t.ServiceID] = true
	}
	return database.Name + data.RestoringSuffix, data.SharedOwnerRole(database.Name), e.err
}

func (e *shareEngine) FinishRestore(_ context.Context, t data.Target, _ data.Credentials, _, kept string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	done := func() {
		delete(e.restoring, t.ServiceID)
		e.kept[t.ServiceID] = append(e.kept[t.ServiceID], kept)
	}
	if e.finish != nil {
		return e.finish(done)
	}
	done()
	return nil
}

func (e *shareEngine) SettleRestores(_ context.Context, t data.Target, _ data.Credentials) ([]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.restoring, t.ServiceID)
	return e.kept[t.ServiceID], nil
}

// loading reports whether a server holds a database a restore fills.
func (e *shareEngine) loading(serviceID int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.restoring[serviceID]
}

// deleted are the databases it was asked to delete.
func (e *shareEngine) deleted() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.dropped)
}

func (e *shareEngine) fail(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.err = err
}

// logins are "database: access access" of every database of one server.
func (e *shareEngine) logins(serviceID int64) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, d := range e.plan[serviceID] {
		s := d.Name + ":"
		for _, l := range d.Logins {
			s += " " + string(l.Access)
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

type sharedHarness struct {
	*harness
	engine *shareEngine
	db     ServiceRef
	id     int64
	// preDeploy, when set, runs as each pre-deploy command (moves).
	preDeploy func(node.JobSpec)
}

func newSharedHarness(t *testing.T) *sharedHarness {
	h := &sharedHarness{harness: newHarness(t), engine: &shareEngine{plan: map[int64][]data.SharedDatabase{}, restoring: map[int64]bool{}, kept: map[int64][]string{}}}
	h.opts.DataEngines = []data.Engine{h.engine}
	h.restart()
	h.db = h.sharedDB("main", "")
	ss, err := h.c.loadService(h.ctx, testSystem.OrgID, h.db)
	if err != nil {
		t.Fatal(err)
	}
	h.id = ss.svc.ID
	return h
}

// app is project's service web, deployed.
func (h *sharedHarness) app(project string) ServiceRef {
	h.t.Helper()
	if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: project}); err != nil {
		h.t.Fatal(err)
	}
	ref := ServiceRef{project, "production", "web"}
	if _, err := h.c.CreateService(h.ctx, testSystem, ref.Env(), apitypes.CreateServiceRequest{Name: "web", Image: "app:1"}); err != nil {
		h.t.Fatal(err)
	}
	h.deploy(ref, "app:1")
	h.waitStatus(ref, 1, apitypes.ReleaseActive)
	return ref
}

func (h *sharedHarness) connect(req apitypes.ConnectDatabaseRequest) apitypes.DatabaseConnection {
	h.t.Helper()
	conn, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", req)
	if err != nil {
		h.t.Fatal(err)
	}
	return conn
}

// joined are the networks main's container is in, by the environments'
// projects, with the name it has there.
func (h *sharedHarness) joined() []string {
	h.t.Helper()
	var out []string
	for _, j := range h.rt.NetworkJoins(h.containerID(h.db, 1)) {
		out = append(out, j.Network+"="+strings.Join(j.Aliases, "+"))
	}
	return out
}

func (h *sharedHarness) network(ref ServiceRef) string {
	h.t.Helper()
	es, err := h.c.loadEnv(h.ctx, testSystem.OrgID, ref.Env())
	if err != nil {
		h.t.Fatal(err)
	}
	return es.public().Network()
}

func TestConnectProjectsToASharedDatabase(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	ledger, docs := h.app("ledger"), h.app("docs")

	own := h.connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	if own.Data != "ledger" || own.Access != apitypes.DatabaseOwner || own.Name != "main" || own.ConnectionLimit != 10 || !slices.Equal(own.Services, []string{"web"}) {
		t.Errorf("its own database: %+v", own)
	}
	h.waitStatus(ledger, 2, apitypes.ReleaseActive)
	spec, _ := h.rt.Spec(h.ctr(ledger, 2))
	url := spec.Env["DATABASE_URL"]
	if !strings.HasPrefix(url, "postgres://"+own.Login+":") || !strings.HasSuffix(url, "@main:5432/ledger") {
		t.Errorf("DATABASE_URL = %s", url)
	}

	same := h.connect(apitypes.ConnectDatabaseRequest{Project: "docs", Data: "ledger", Variable: "LEDGER_URL", Limit: 3})
	if same.Data != "ledger" || same.Access != apitypes.DatabaseRead || same.Owner != "ledger" || same.ConnectionLimit != 3 {
		t.Errorf("another project's database: %+v", same)
	}
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	second := h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	if second.Name != "main-docs" || second.Data != "docs" {
		t.Errorf("a second connection: %+v", second)
	}
	h.waitStatus(docs, 3, apitypes.ReleaseActive)
	if got := h.engine.logins(h.id); got != "docs: owner, ledger: owner read" {
		t.Errorf("logins: %s", got)
	}
	if got, want := h.joined(), []string{h.network(ledger) + "=main", h.network(docs) + "=main"}; !slices.Equal(got, want) {
		t.Errorf("networks %q, want %q", got, want)
	}
	sd, err := h.c.SharedDatabase(h.ctx, testSystem, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(sd.Connections) != 3 || sd.ConnectionsLeft != 100-10-10-3-10 || sd.Trouble != "" {
		t.Errorf("shared database: %+v", sd)
	}

	// Its own data has a size; what it only reads is the other project's.
	if own, read := sd.Connections[0], sd.Connections[1]; own.SizeBytes == nil || *own.OpenConnections != 2 || read.SizeBytes != nil || *read.OpenConnections != 2 {
		t.Errorf("usage: %+v, %+v", own, read)
	}
	all, err := h.c.ListDatabases(h.ctx, testSystem)
	if err != nil || len(all) != 1 || !slices.Equal(all[0].Projects, []string{"docs", "ledger"}) {
		t.Errorf("listed: %+v, %v", all, err)
	}
	view, err := h.c.Overview(h.ctx, testSystem, "docs")
	if err != nil {
		t.Fatal(err)
	}
	if in := view.Environments[0].Databases; len(in) != 2 || in[0].Database != "main" || in[0].Data != "ledger" || in[0].Access != apitypes.DatabaseRead || in[1].Name != "main-docs" {
		t.Errorf("docs is connected to %+v", in)
	}
	links, err := h.c.ServiceLinks(h.ctx, testSystem, docs.Env())
	if err != nil || len(links) != 2 || links[0].From != "web" || links[0].To != "main" || !slices.Equal(links[0].Variables, []string{"LEDGER_URL"}) {
		t.Errorf("docs' links: %+v, %v", links, err)
	}

	// A restarted database comes back in every network, with every login.
	h.engine.mu.Lock()
	clear(h.engine.plan)
	h.engine.mu.Unlock()
	h.deploy(h.db, "postgres:17-alpine")
	h.waitStatus(h.db, 2, apitypes.ReleaseActive)
	back := func() bool {
		return len(h.rt.NetworkJoins(h.containerID(h.db, 2))) == 2 && h.engine.logins(h.id) == "docs: owner, ledger: owner read"
	}
	eventually(t, "the new container in the projects' networks", back)

	// So does one started again without a deploy, as after a restore.
	ss, err := h.c.loadService(h.ctx, testSystem.OrgID, h.db)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := h.c.store.GetActiveRelease(h.ctx, h.id)
	if err != nil {
		t.Fatal(err)
	}
	before := rel.ContainerID
	if err := h.c.removeContainer(h.ctx, ss.env.ServerID, before, keepData); err != nil {
		t.Fatal(err)
	}
	if err := h.c.restartRelease(h.ctx, ss, rel); err != nil {
		t.Fatal(err)
	}
	if h.containerID(h.db, 2) == before {
		t.Fatal("the container is the same one")
	}
	eventually(t, "the container started again in the projects' networks", back)
}

// A second connection to a server doesn't make the first one's address new.
func TestRollBackBeforeASecondConnection(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	h.app("ledger")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	docs := h.app("docs")
	if _, err := h.c.CreateService(h.ctx, testSystem, docs.Env(), apitypes.CreateServiceRequest{Name: "main"}); err != nil {
		t.Fatal(err)
	}
	h.rename(ServiceRef{docs.Project, docs.Environment, "main"}, "helper")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs", Service: "web"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	h.setVars(docs, map[string]string{"MODE": "old"})
	before := h.redeploy(docs)
	h.minutePasses("services.created_at", "releases.created_at", "service_places.since", "service_places.left_at", "database_connections.created_at")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs", Service: "web", Data: "ledger", Variable: "LEDGER_URL"})
	h.waitStatus(docs, before.Number+1, apitypes.ReleaseActive)
	h.setVars(docs, map[string]string{"MODE": "new"})
	r, err := h.c.Rollback(h.ctx, testSystem, docs, before.Number)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(docs, r.Number)
	if s := h.spec(docs, r.Number); s.Env["MODE"] != "old" {
		t.Errorf("rolled back to %v", s.Env)
	}
}

// Another project's data takes a say over that project, and its trouble
// doesn't keep others from connecting.
func TestConnectBesideAnotherProjectsData(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	h.enforce()
	ledger, docs := h.app("ledger"), h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	h.waitStatus(ledger, 2, apitypes.ReleaseActive)

	admin := h.user("admin@example.com", apitypes.ScopeAdmin)
	if _, err := h.c.CreateRole(h.ctx, admin, apitypes.RoleRequest{Name: "Databases", Permissions: []string{"databases.manage"}}); err != nil {
		t.Fatal(err)
	}
	dba := grantedPerson(h.harness, admin, "dba@example.com", apitypes.GrantRequest{Role: "Databases"},
		apitypes.GrantRequest{Role: "variables:edit", Project: "docs"}, apitypes.GrantRequest{Role: "deploy:edit", Project: "docs"})
	if _, err := h.c.ConnectDatabase(h.ctx, dba, "main", apitypes.ConnectDatabaseRequest{Project: "docs", Data: "ledger"}); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("someone without ledger shares its data: %v", err)
	}

	h.engine.fail(&data.SharedDatabaseError{Database: "ledger", Err: errors.New("a lock is held")})
	if _, err := h.c.ConnectDatabase(h.ctx, dba, "main", apitypes.ConnectDatabaseRequest{Project: "docs"}); err != nil {
		t.Errorf("connect beside another project's trouble: %v", err)
	}
	h.engine.fail(nil)
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
}

func TestConnectToASharedDatabaseIsRefused(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	h.app("ledger")
	h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	h.waitStatus(ServiceRef{"ledger", "production", "web"}, 2, apitypes.ReleaseActive)
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "docs", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"docs", "staging"}, apitypes.CreateServiceRequest{Name: "web", Image: "app:1"}); err != nil {
		t.Fatal(err)
	}
	for why, req := range map[string]apitypes.ConnectDatabaseRequest{
		"outside production":           {Project: "docs", Environment: "staging"},
		"holds no database named nope": {Project: "docs", Data: "nope"},
		"room for 80 more":             {Project: "docs", Limit: 81},
		"has DATABASE_URL already":     {Project: "ledger", Data: "ledger"},
		"already connected":            {Project: "ledger", Data: "ledger", Variable: "OTHER_URL"},
		"not found":                    {Project: "docs", Service: "api"},
		"shared database, which holds": {Project: "main"},
	} {
		if _, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", req); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%+v: %v, want %q", req, err, why)
		}
	}
	dev := h.user("dev@example.com", apitypes.ScopeDeploy)
	if _, err := h.c.ConnectDatabase(h.ctx, dev, "main", apitypes.ConnectDatabaseRequest{Project: "docs"}); err == nil {
		t.Error("a developer connects a project")
	}

	// What the server refuses leaves nothing connected.
	h.engine.fail(errors.New("out of disk"))
	if _, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "docs"}); err == nil || !strings.Contains(err.Error(), "out of disk") {
		t.Errorf("connect with a broken server: %v", err)
	}
	h.engine.fail(nil)
	if sd, err := h.c.SharedDatabase(h.ctx, testSystem, "main", ""); err != nil || len(sd.Connections) != 1 || len(sd.Unused) != 0 {
		t.Errorf("left after a failure: %+v, %v", sd, err)
	}
	// A service can't take the connection's name.
	if _, err := h.c.CreateService(h.ctx, testSystem, EnvRef{"ledger", "production"}, apitypes.CreateServiceRequest{Name: "main", Image: "app:1"}); err == nil {
		t.Error("a service is named as the connection")
	}
}

// Connecting waits for a deploy, so the variable never stays behind;
// disconnecting doesn't, and says what is left.
func TestSharedDatabaseDuringADeploy(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	ledger, docs := h.app("ledger"), h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	h.waitStatus(ledger, 2, apitypes.ReleaseActive)
	release := h.rt.HoldHealthChecks()
	defer release()
	for _, ref := range []ServiceRef{ledger, docs} {
		if _, err := h.c.DeployImage(h.ctx, testSystem, ref, apitypes.DeployImageRequest{Image: "app:2"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "docs"}); CodeOf(err) != apitypes.CodeDeployInProgress {
		t.Errorf("connect during a deploy: %v", err)
	}
	out, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", ledger.Env(), "", "")
	if err != nil || !strings.Contains(out.Note, "dock apply") {
		t.Errorf("disconnect during a deploy: %+v, %v", out, err)
	}
	if got := h.engine.logins(h.id); got != "ledger:" {
		t.Errorf("logins: %s", got)
	}
}

func TestDisconnectFromASharedDatabase(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	ledger, docs := h.app("ledger"), h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs", Data: "ledger", Access: apitypes.DatabaseWrite})
	h.waitStatus(ledger, 2, apitypes.ReleaseActive)
	h.waitStatus(docs, 2, apitypes.ReleaseActive)

	for what, err := range map[string]error{
		"archive the database's project": func() error { _, err := h.c.ArchiveProject(h.ctx, testSystem, "main"); return err }(),
		"archive its service":            func() error { _, err := h.c.ArchiveService(h.ctx, testSystem, h.db); return err }(),
	} {
		if err == nil || !strings.Contains(err.Error(), "docs/production, ledger/production") {
			t.Errorf("%s while it is used: %v", what, err)
		}
	}

	out, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", docs.Env(), "", "")
	if err != nil || !slices.Equal(out.Unset, []string{"web.DATABASE_URL"}) || out.Note != "" {
		t.Fatalf("disconnect: %+v, %v", out, err)
	}
	h.waitStatus(docs, 3, apitypes.ReleaseActive)
	if url, ok := h.revealed(docs)["DATABASE_URL"]; ok {
		t.Errorf("DATABASE_URL is still %s", url)
	}
	if got := h.engine.logins(h.id); got != "ledger: owner" {
		t.Errorf("logins: %s", got)
	}
	if got := h.joined(); !slices.Equal(got, []string{h.network(ledger) + "=main"}) {
		t.Errorf("networks %q", got)
	}

	// An archived project's login ends, its data stays, and whoever
	// connects to it next owns it.
	if _, err := h.c.ArchiveProject(h.ctx, testSystem, "ledger"); err != nil {
		t.Fatal(err)
	}
	if got := h.engine.logins(h.id); got != "ledger:" {
		t.Errorf("logins after archiving: %s", got)
	}
	if sd, err := h.c.SharedDatabase(h.ctx, testSystem, "main", ""); err != nil || !slices.Equal(sd.Unused, []string{"ledger"}) {
		t.Errorf("unused: %+v, %v", sd, err)
	}
	if _, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "docs", Data: "ledger", Access: apitypes.DatabaseRead}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("read only on a database nobody owns: %v", err)
	}
	if conn := h.connect(apitypes.ConnectDatabaseRequest{Project: "docs", Data: "ledger"}); conn.Access != apitypes.DatabaseOwner {
		t.Errorf("access to a database nobody owns: %s", conn.Access)
	}

	// Without its last service a shared database is an archived project.
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", docs.Env(), "", ""); err != nil {
		t.Fatal(err)
	}
	if svc, err := h.c.ArchiveService(h.ctx, testSystem, h.db); err != nil || svc.ArchivedAt == nil {
		t.Fatalf("archive the service: %+v, %v", svc, err)
	}
	if p, err := h.c.GetProject(h.ctx, testSystem, "main"); err != nil || p.ArchivedAt == nil {
		t.Errorf("its project: %+v, %v", p, err)
	}
}

// A copy of an environment gets a new database in the shared one, under
// the same name, and a preview's goes when it closes. Where that can't be,
// the copy lacks the variables for it and says so.
func TestCopiesGetASharedDatabaseOfTheirOwn(t *testing.T) {
	t.Parallel()
	h, _, _, appHook := previewHarness(t)
	engine := &shareEngine{plan: map[int64][]data.SharedDatabase{}}
	h.opts.DataEngines = []data.Engine{engine}
	h.restart()
	h.define("copy", "live", "mine")
	db := h.sharedDB("main", "staging")
	ss, err := h.c.loadService(h.ctx, testSystem.OrgID, db)
	if err != nil {
		t.Fatal(err)
	}
	web := ServiceRef{"shop", "staging", "web"}
	if _, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "shop", Environment: "staging", Service: "web", Variable: "MAIN_URL"}); err != nil {
		t.Fatal(err)
	}
	h.set(web.Env(), "", map[string]string{"SHARED_URL": "${{main.DATABASE_URL}}"}, true)
	h.set(web.Env(), "web", map[string]string{"VIA": "${{shared.SHARED_URL}}"}, true)
	clone := func(a Actor, name string, kind apitypes.EnvironmentKind) apitypes.CloneResult {
		t.Helper()
		res, err := h.c.CloneEnvironment(h.ctx, a, web.Env(), apitypes.CloneEnvironmentRequest{Name: name, Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	pull := func(id string, ev prEvent) {
		t.Helper()
		ev.number, ev.sha, ev.updated = 7, shaA, time.Now()
		if _, err := h.deliver(appHook, id, ev); err != nil {
			t.Fatal(err)
		}
	}
	urls := func(env string) string {
		got := h.revealed(ServiceRef{"shop", env, "web"})
		return got["MAIN_URL"] + got["VIA"]
	}

	if res := clone(testSystem, "copy", ""); !slices.Equal(res.Databases, []string{"main"}) || strings.Contains(strings.Join(res.NotCopied, ""), "shared") {
		t.Errorf("a clone's databases: %q, not copied: %q", res.Databases, res.NotCopied)
	}
	pull("d1", prEvent{action: "opened"})
	h.settled("pr-7")
	for _, env := range []string{"copy", "pr-7"} {
		if got := urls(env); got != "${{main.DATABASE_URL}}${{shared.SHARED_URL}}" {
			t.Errorf("%s's variables: %s", env, got)
		}
	}
	if got := engine.logins(ss.svc.ID); got != "shop: owner, shop_copy: owner, shop_pr-7: owner" {
		t.Errorf("logins: %s", got)
	}
	if _, err := h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "shop", Environment: "copy", Service: "web", Variable: "OTHER_URL", Data: "shop_pr-7"}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("connect to a preview's data: %v", err)
	}
	if _, err := h.c.RestoreBackup(h.ctx, testSystem, db, apitypes.RestoreBackupRequest{Snapshot: "aaaa1111", Database: "shop_pr-7"}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("restore a preview's data: %v", err)
	}
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", EnvRef{"shop", "pr-7"}, "", ""); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("disconnect a preview: %v", err)
	}
	if _, err := h.c.ApplyProject(h.ctx, testSystem, "shop", apitypes.ApplyRequest{File: "version = 1\n[[environments]]\nname = \"pr-7\"\nkind = \"non_production\"\nshared_databases = [{ name = \"other\", database = \"main\", data = \"shop\" }]\n"}); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("connect a preview to its base's data with a file: %v", err)
	}
	// Deleting it may take long, and holds up nobody.
	dropping, drop := make(chan struct{}), make(chan struct{})
	started, finish := sync.OnceFunc(func() { close(dropping) }), sync.OnceFunc(func() { close(drop) })
	t.Cleanup(finish)
	engine.drop = func() { started(); <-drop }
	pull("d2", prEvent{action: "closed"})
	select {
	case <-dropping:
	case <-time.After(waitLimit):
		t.Fatal("the preview's data isn't deleted")
	}
	eventually(t, "the others to go on while the preview's data is deleted", func() bool {
		return h.c.shared.Sync(h.ctx, ss.svc.ID) == nil && engine.logins(ss.svc.ID) == "shop: owner, shop_copy: owner"
	})
	finish()
	eventually(t, "the preview's data to go", func() bool {
		return engine.logins(ss.svc.ID) == "shop: owner, shop_copy: owner" && slices.Equal(engine.deleted(), []string{"shop_pr-7"})
	})

	const vars = "the shared database main (shared.SHARED_URL, web.MAIN_URL, web.VIA): "
	deployer := testSystem
	deployer.Scope = apitypes.ScopeDeploy
	for name, res := range map[string]apitypes.CloneResult{
		"live": clone(testSystem, "live", apitypes.KindProduction), "mine": clone(deployer, "mine", ""),
	} {
		if len(res.Databases) > 0 || !slices.ContainsFunc(res.NotCopied, func(s string) bool { return strings.HasPrefix(s, vars) }) || urls(name) != "" {
			t.Errorf("%s: databases %q, not copied %q, variables %s", name, res.Databases, res.NotCopied, urls(name))
		}
	}
	h.servicePreviews(web, apitypes.SetServicePreviewsRequest{Build: true, AllowForks: true})
	pull("d3", prEvent{action: "reopened", fork: true})
	pv, err := h.c.GetPreview(h.ctx, testSystem, EnvRef{"shop", "pr-7"})
	if err != nil || !strings.Contains(pv.Event, "without "+vars) || urls("pr-7") != "" {
		t.Errorf("a fork's preview: %q, %v", pv.Event, err)
	}
}

// A project file carries a project's shared databases to a new one, which
// gets databases and logins of its own there.
func TestProjectFileConnectsSharedDatabases(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	ledger, docs := h.app("ledger"), h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	h.waitStatus(ledger, 2, apitypes.ReleaseActive)
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs", Data: "ledger", Variable: "LEDGER_URL", Limit: 3})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs"})
	h.waitStatus(docs, 3, apitypes.ReleaseActive)

	ex, file := h.exportTOML("docs")
	if got := ex.Environments[0].SharedDatabases; !slices.Equal(got, []apitypes.SharedDatabaseExport{
		{Name: "main", Data: "ledger", Access: apitypes.DatabaseRead, ConnectionLimit: 3}, {Name: "main-docs", Database: "main"},
	}) {
		t.Fatalf("exported: %+v", got)
	}
	plan := func(a Actor, project, file string) apitypes.ApplyPlan {
		t.Helper()
		p, err := h.c.PlanProject(h.ctx, a, project, apitypes.ApplyRequest{File: file})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	connects := []string{"production shared_database add main", "production shared_database add main-docs"}
	if p := plan(testSystem, "copy", file); !slices.Equal(lines(p.Changes)[2:4], connects) || len(p.Manual) != 0 {
		t.Errorf("plan: %q, needs you: %q", lines(p.Changes), lines(p.Manual))
	}

	deployer := testSystem
	deployer.Scope = apitypes.ScopeDeploy
	if _, err := h.c.ApplyProject(h.ctx, deployer, "docs", apitypes.ApplyRequest{File: strings.ReplaceAll(file, "main-docs", "more")}); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("connect with a file without the permission: %v", err)
	}
	if _, err := h.c.ApplyProject(h.ctx, testSystem, "copy", apitypes.ApplyRequest{File: file, Deploy: true}); err != nil {
		t.Fatal(err)
	}
	copied := ServiceRef{"copy", "production", "web"}
	h.waitStatus(copied, 1, apitypes.ReleaseActive)
	if got := h.engine.logins(h.id); got != "copy: owner, docs: owner, ledger: owner read read" {
		t.Errorf("logins: %s", got)
	}
	spec, _ := h.rt.Spec(h.ctr(copied, 1))
	if url := spec.Env["DATABASE_URL"]; !strings.HasSuffix(url, "@main:5432/copy") || !strings.HasSuffix(spec.Env["LEDGER_URL"], "@main:5432/ledger") {
		t.Errorf("DATABASE_URL = %s, LEDGER_URL = %s", url, spec.Env["LEDGER_URL"])
	}

	_, file = h.exportTOML("copy")
	if p := plan(testSystem, "copy", file); len(p.Changes)+len(p.Kept)+len(p.Manual) != 0 {
		t.Errorf("its own export plans %q, keeps %q, needs you for %q", lines(p.Changes), lines(p.Kept), lines(p.Manual))
	}
	edit := func(old, repl string) string {
		t.Helper()
		if !strings.Contains(file, old) {
			t.Fatalf("no %s in\n%s", old, file)
		}
		return strings.Replace(file, old, repl, 1)
	}
	if _, err := h.c.ApplyProject(h.ctx, testSystem, "copy", apitypes.ApplyRequest{File: edit("connection_limit = 3", "connection_limit = 7")}); err != nil {
		t.Fatal(err)
	}
	sd, err := h.c.SharedDatabase(h.ctx, testSystem, "main", "")
	if err != nil || !slices.ContainsFunc(sd.Connections, func(c apitypes.DatabaseConnection) bool { return c.Project == "copy" && c.ConnectionLimit == 7 }) {
		t.Errorf("after a new limit: %+v, %v", sd.Connections, err)
	}
	file = strings.Replace(file, "connection_limit = 3", "connection_limit = 7", 1)
	if p := plan(testSystem, "copy", edit("'read'", "'write'")); !slices.Equal(lines(p.Manual), []string{"production shared_database update main"}) || len(p.Changes) != 0 {
		t.Errorf("another access: %q, needs you: %q", lines(p.Changes), lines(p.Manual))
	}
	if p := plan(testSystem, "copy", edit(", {name = 'main-docs', database = 'main'}", "")); !slices.Equal(lines(p.Kept), []string{"production shared_database remove main-docs"}) {
		t.Errorf("one left out: kept %q", lines(p.Kept))
	}
	for change, want := range map[string]string{
		`"nope"`: `no shared database is named "nope"`,
		`"web"`:  `no shared database is named "web"`,
	} {
		if _, err := h.c.ApplyProject(h.ctx, testSystem, "other", apitypes.ApplyRequest{File: edit("database = 'main'", "database = "+change)}); CodeOf(err) != apitypes.CodeNotFound || !strings.Contains(err.Error(), want) {
			t.Errorf("a file with the shared database %s: %v", change, err)
		}
	}
	if got := h.engine.logins(h.id); got != "copy: owner, docs: owner, ledger: owner read read" {
		t.Errorf("logins after files that can't be applied: %s", got)
	}
	if _, err := h.c.CreateService(h.ctx, testSystem, copied.Env(), apitypes.CreateServiceRequest{Name: "cache", Image: "cache:1"}); err != nil {
		t.Fatal(err)
	}
	clash := "version = 1\n[[environments]]\nname = \"production\"\nshared_databases = [{ name = \"cache\", database = \"main\" }]\n"
	if _, err := h.c.PlanProject(h.ctx, testSystem, "copy", apitypes.ApplyRequest{File: clash}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("a shared database named as a service: %v", err)
	}
}

// Dock's own name for a second connection is longer than a service's may be.
func TestProjectFileWithALongConnectionName(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	h.app("ledger")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	long := strings.Repeat("a", 32)
	web := h.app(long)
	h.connect(apitypes.ConnectDatabaseRequest{Project: long, Data: "ledger", Variable: "LEDGER_URL"})
	h.waitStatus(web, 2, apitypes.ReleaseActive)
	h.connect(apitypes.ConnectDatabaseRequest{Project: long})
	ex, file := h.exportTOML(long)
	if got := ex.Environments[0].SharedDatabases; len(got) != 2 || got[1].Name != "main-"+long {
		t.Fatalf("exported: %+v", got)
	}
	for project, changes := range map[string]bool{long: false, "copy": true} {
		p, err := h.c.PlanProject(h.ctx, testSystem, project, apitypes.ApplyRequest{File: file})
		if err != nil || len(p.Changes) > 0 != changes {
			t.Errorf("the file for %s plans %q, %v", project, lines(p.Changes), err)
		}
	}
}

// A project file whose connections can't be made, or that would take a
// project's data, makes nothing at all.
func TestProjectFileThatCantConnectMakesNothing(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	h.define("dev")
	releases := map[string]int64{}
	connect := func(req apitypes.ConnectDatabaseRequest) {
		t.Helper()
		if releases[req.Project] == 0 {
			h.app(req.Project)
			releases[req.Project] = 1
		}
		h.connect(req)
		releases[req.Project]++
		h.waitStatus(ServiceRef{req.Project, "production", "web"}, releases[req.Project], apitypes.ReleaseActive)
	}
	connect(apitypes.ConnectDatabaseRequest{Project: "ledger"})
	connect(apitypes.ConnectDatabaseRequest{Project: "docs", Data: "ledger", Variable: "LEDGER_URL"})
	connect(apitypes.ConnectDatabaseRequest{Project: "gone"})
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", EnvRef{"gone", "production"}, "", ""); err != nil {
		t.Fatal(err)
	}
	file := func(env, databases string) string {
		return "[[environments]]\nname = \"" + env + "\"\nshared_databases = [" + databases + "]\n"
	}
	deployer := testSystem
	deployer.Scope = apitypes.ScopeDeploy
	const own = `{ name = "main" }`
	for what, c := range map[string]struct {
		file string
		code apitypes.ErrorCode
		as   *Actor
	}{
		"data that isn't there":           {file("production", `{ name = "main", data = "nope" }`), apitypes.CodeNotFound, nil},
		"data nobody owns":                {file("production", `{ name = "main", data = "gone" }`), apitypes.CodeConflict, nil},
		"more connections than there are": {file("production", `{ name = "main", connection_limit = 60 }, { name = "more", database = "main", connection_limit = 60 }`), apitypes.CodeConflict, nil},
		"the same data twice":             {file("production", `{ name = "main", data = "ledger" }, { name = "more", database = "main", data = "ledger" }`), apitypes.CodeConflict, nil},
		"none for its second one":         {file("production", own) + file("staging", own), apitypes.CodeValidation, nil},
		"no permission":                   {file("production", own), apitypes.CodeForbidden, &deployer},
	} {
		if c.as == nil {
			c.as = &testSystem
			if _, err := h.c.PlanProject(h.ctx, testSystem, "fresh", apitypes.ApplyRequest{File: "version = 1\n" + c.file}); CodeOf(err) != c.code {
				t.Errorf("%s: planned with %v", what, err)
			}
		}
		if _, err := h.c.ApplyProject(h.ctx, *c.as, "fresh", apitypes.ApplyRequest{File: "version = 1\n" + c.file}); CodeOf(err) != c.code {
			t.Errorf("%s: applied with %v", what, err)
		}
		if _, err := h.c.GetProject(h.ctx, testSystem, "fresh"); CodeOf(err) != apitypes.CodeNotFound {
			t.Fatalf("%s: the project is there, %v", what, err)
		}
	}
	// Whoever may not connect isn't told what the database holds.
	limited := testSystem
	limited.Scope = apitypes.ScopeRead
	for _, data := range []string{"ledger", "nope"} {
		if _, err := h.c.PlanProject(h.ctx, limited, "docs", apitypes.ApplyRequest{File: "version = 1\n" + file("production", `{ name = "other", database = "main", data = "`+data+`" }`)}); err != nil {
			t.Errorf("a reader plans to use %s: %v", data, err)
		}
	}
	if _, err := h.c.StopService(h.ctx, testSystem, h.db); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.ApplyProject(h.ctx, testSystem, "fresh", apitypes.ApplyRequest{File: "version = 1\n" + file("production", own)}); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "isn't running") {
		t.Errorf("a shared database that is stopped: %v", err)
	}
	if _, err := h.c.StartService(h.ctx, testSystem, h.db); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(h.db, 2, apitypes.ReleaseActive)
	connect(apitypes.ConnectDatabaseRequest{Project: "docs", Variable: "OWN_URL"})
	clash := file("production", "") + "[[environments.services]]\nname = \"main\"\nimage = \"app:1\"\n"
	if _, err := h.c.PlanProject(h.ctx, testSystem, "docs", apitypes.ApplyRequest{File: "version = 1\n" + clash}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("a service named as a connection: %v", err)
	}
	// One gives up room that the other takes.
	apply := func(project, file string) {
		t.Helper()
		if _, err := h.c.ApplyProject(h.ctx, testSystem, project, apitypes.ApplyRequest{File: "version = 1\n" + file}); err != nil {
			t.Fatal(err)
		}
	}
	limits := func(databases string) { apply("docs", file("production", databases)) }
	limits(`{ name = "main", data = "ledger", connection_limit = 5 }, { name = "main-docs", database = "main", connection_limit = 60 }`)
	limits(`{ name = "main", data = "ledger", connection_limit = 60 }, { name = "main-docs", database = "main", connection_limit = 5 }`)

	// What is left of two still has the first one's address.
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", EnvRef{"docs", "production"}, "ledger", ""); err != nil {
		t.Fatal(err)
	}
	h.sharedDB("other", "")
	if _, err := h.c.PlanProject(h.ctx, testSystem, "docs", apitypes.ApplyRequest{File: "version = 1\n" + file("production", `{ name = "main", database = "other" }`)}); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("a connection to one server by another's address: %v", err)
	}

	// A limit goes to the server the connection is to, though by now
	// another one is nearer by name.
	dev := h.sharedDB("main", "dev")
	apply("ledger", file("staging", own))
	h.sharedDB("main", "staging")
	apply("ledger", file("staging", `{ name = "main", connection_limit = 7 }`))
	ss, err := h.c.loadService(h.ctx, testSystem.OrgID, dev)
	if err != nil {
		t.Fatal(err)
	}
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	if got := h.engine.plan[ss.svc.ID]; len(got) != 1 || len(got[0].Logins) != 1 || got[0].Logins[0].Limit != 7 {
		t.Errorf("the first server has %+v", got)
	}
}

// A release that used a shared database under a name a service has now
// doesn't come back with that address.
func TestRollBackAfterADisconnect(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	docs := h.app("docs")
	helper := ServiceRef{docs.Project, docs.Environment, "helper"}
	if _, err := h.c.CreateService(h.ctx, testSystem, docs.Env(), apitypes.CreateServiceRequest{Name: "main"}); err != nil {
		t.Fatal(err)
	}
	columns := []string{"services.created_at", "releases.created_at", "service_places.since", "service_places.left_at", "database_connections.created_at", "connection_places.since", "connection_places.left_at"}
	h.rename(ServiceRef{docs.Project, docs.Environment, "main"}, "helper")
	h.minutePasses(columns...)
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs", Service: "web"})
	h.waitStatus(docs, 2, apitypes.ReleaseActive)
	h.minutePasses(columns...)
	h.setVars(docs, map[string]string{"DB_HOST": "main"})
	before := h.redeploy(docs)
	h.minutePasses(columns...)
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", docs.Env(), "", ""); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(docs, before.Number+1, apitypes.ReleaseActive)
	h.setVars(docs, map[string]string{"DB_HOST": "elsewhere"})
	h.redeploy(docs)
	h.minutePasses(columns...)
	h.rename(helper, "main")
	r, err := h.c.Rollback(h.ctx, testSystem, docs, before.Number)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(docs, r.Number)
	if s := h.spec(docs, r.Number); s.Env["DB_HOST"] != "elsewhere" {
		t.Errorf("rolled back to an address that is another service's now: %v", s.Env)
	}
}
