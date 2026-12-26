package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/data/pg"
	"github.com/NordTempo/tempoDock/internal/datapanel"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/store"
)

// user creates a user with a role in the test org and returns them as an
// actor there. They aren't an operator.
func (h *harness) user(email string, role apitypes.Scope) Actor {
	h.t.Helper()
	u, err := h.c.createUser(h.ctx, apitypes.CreateUserRequest{Email: email, Name: email, Password: "password-123456", Role: role}, 1)
	if err != nil {
		h.t.Fatal(err)
	}
	a, err := h.c.actIn(h.ctx, userActor(u), "", apitypes.ScopeAdmin)
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

// token creates a token as by and returns it as an authenticated actor.
func (h *harness) token(by Actor, req apitypes.CreateTokenRequest) Actor {
	h.t.Helper()
	created, err := h.c.createToken(h.ctx, by, req)
	if err != nil {
		h.t.Fatal(err)
	}
	a, err := h.c.AuthenticateToken(h.ctx, created.Secret, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

// setVars sets a service's variables and applies them, waiting for the
// config releases.
func (h *harness) setVars(ref ServiceRef, vars map[string]string) {
	h.t.Helper()
	if _, err := h.c.SetVariables(h.ctx, testSystem, ref.Env(), apitypes.SetVariablesRequest{Service: ref.Service, Set: vars}); err != nil {
		h.t.Fatal(err)
	}
	applied, err := h.c.ApplyChanges(h.ctx, testSystem, ref.Env())
	if err != nil {
		h.t.Fatal(err)
	}
	for _, r := range applied.Releases {
		h.wait(ServiceRef{ref.Project, ref.Environment, r.Service}, r.Number)
	}
}

func TestDatabaseDetection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		image, setting string
		want           apitypes.DataEngine
		by             apitypes.DataDetection
	}{
		{"postgres:17", "", apitypes.EnginePostgres, apitypes.DetectedByImage},
		{"docker.io/library/postgres:17-alpine@sha256:abc", "", apitypes.EnginePostgres, apitypes.DetectedByImage},
		{"ghcr.io/supabase/postgres:15", "", apitypes.EnginePostgres, apitypes.DetectedByImage},
		{"bitnami/postgresql-repmgr:16", "", "", ""},
		{"timescale/timescaledb-ha:pg16", "", apitypes.EnginePostgres, apitypes.DetectedByImage},
		{"localhost:5000/pgvector/pgvector:pg17", "", apitypes.EnginePostgres, apitypes.DetectedByImage},
		{"postgres:17", "none", "", ""},
		{"myorg/db:1", "postgres", apitypes.EnginePostgres, apitypes.DetectedBySetting},
		{"mysql:8.4", "", apitypes.EngineMySQL, apitypes.DetectedByImage},
		{"docker.io/library/mariadb:11.4", "", apitypes.EngineMySQL, apitypes.DetectedByImage},
		{"bitnami/mariadb:11", "", apitypes.EngineMySQL, apitypes.DetectedByImage},
		{"myorg/db:1", "mysql", apitypes.EngineMySQL, apitypes.DetectedBySetting},
		{"myorg/db:1", "oracle", "", ""},
		{"redis:7", "", apitypes.EngineRedis, apitypes.DetectedByImage},
		{"valkey/valkey:8", "", apitypes.EngineRedis, apitypes.DetectedByImage},
		{"", "", "", ""},
	} {
		engine, by := detectDatabase(store.Service{Image: tc.image, Database: tc.setting})
		if engine != tc.want || by != tc.by {
			t.Errorf("%s (%q): %s %s", tc.image, tc.setting, engine, by)
		}
	}
}

// TestMySQLConnection: a MySQL or MariaDB service's owner is root with
// the image's root password and database, or comes from a mysql:// URL,
// whose missing database means every user database.
func TestMySQLConnection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Image: "mariadb:11.4"})
	h.setVars(db, map[string]string{"MARIADB_ROOT_PASSWORD": "pw", "MARIADB_DATABASE": "shop"})
	h.deploy(db, "mariadb:11.4")
	conn := func() (dbConn, error) {
		t.Helper()
		ss, err := h.c.loadService(h.ctx, 1, db)
		if err != nil {
			t.Fatal(err)
		}
		return h.c.dbConnection(h.ctx, ss)
	}
	eventually(t, "the database to run", func() bool { _, err := conn(); return !errors.Is(err, errNotRunning) })
	if got, err := conn(); err != nil || got.owner.User != "root" || got.owner.Password != "pw" || got.database != "shop" || got.port != 3306 {
		t.Fatalf("from MARIADB_*: %+v %v", got, err)
	}
	h.setVars(db, map[string]string{"MYSQL_URL": "mysql://admin:p%40w@db:3307"})
	if got, err := conn(); err != nil || got.owner.User != "admin" || got.owner.Password != "p@w" || got.database != "" || got.port != 3307 {
		t.Fatalf("from MYSQL_URL: %+v %v", got, err)
	}
	h.setVars(db, map[string]string{"DATABASE_URL": "postgres://u:p@db/x"})
	if _, err := conn(); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "mysql://") {
		t.Fatalf("a postgres URL on MySQL: %v", err)
	}

	// An image Dock doesn't know takes the mysql setting.
	other := h.service("other", apitypes.CreateServiceRequest{Image: "myorg/db:1"})
	mysql := apitypes.DatabaseMySQL
	if svc, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, other, apitypes.UpdateDatabaseSettingsRequest{Database: &mysql}); err != nil ||
		svc.Database != apitypes.DatabaseMySQL || svc.DataEngine != apitypes.EngineMySQL {
		t.Fatalf("mysql setting: %+v %v", svc, err)
	}
}

// Two people who each change one of the settings at the same time both keep
// their change.
func TestDatabaseSettingsAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Image: "myorg/db:1"})
	for i := range 20 {
		kind := []apitypes.DatabaseSetting{apitypes.DatabaseMySQL, apitypes.DatabasePostgres}[i%2]
		variable := fmt.Sprintf("URL_%d", i)
		var wg sync.WaitGroup
		for _, req := range []apitypes.UpdateDatabaseSettingsRequest{{Database: &kind}, {DatabaseURLVariable: &variable}} {
			wg.Go(func() {
				if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, req); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if s, err := h.c.GetService(h.ctx, testSystem, db); err != nil || s.Database != kind || s.DatabaseURLVariable != variable {
			t.Fatalf("after setting %q and %q: %q and %q, %v", kind, variable, s.Database, s.DatabaseURLVariable, err)
		}
	}
}

func TestDataConnection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Image: "postgres:17"})
	api := h.service("api", apitypes.CreateServiceRequest{})
	conn := func() (dbConn, error) {
		t.Helper()
		ss, err := h.c.loadService(h.ctx, 1, db)
		if err != nil {
			t.Fatal(err)
		}
		return h.c.dbConnection(h.ctx, ss)
	}
	if _, err := conn(); !errors.Is(err, errNotRunning) {
		t.Fatalf("not deployed: %v", err)
	}
	if info, err := h.c.DataInfo(h.ctx, testSystem, db); err != nil || info.Status != apitypes.DataNotRunning || info.DetectedBy != apitypes.DetectedByImage {
		t.Fatalf("info before deploy: %+v %v", info, err)
	}

	h.setVars(db, map[string]string{"POSTGRES_USER": "app", "POSTGRES_PASSWORD": "pw"})
	h.deploy(db, "postgres:17")
	// The service turns running when its container's start event is
	// handled, which can trail the release going live.
	eventually(t, "the database to run", func() bool { _, err := conn(); return !errors.Is(err, errNotRunning) })
	got, err := conn()
	if err != nil || got.owner.User != "app" || got.owner.Password != "pw" || got.database != "app" || got.port != 5432 || got.containerID == "" || got.serverID != h.c.localID {
		t.Fatalf("from POSTGRES_*: %+v %v", got, err)
	}
	if info, _ := h.c.DataInfo(h.ctx, testSystem, db); info.Status != apitypes.DataSetupNeeded {
		t.Fatalf("info before setup: %+v", info)
	}

	h.setVars(db, map[string]string{"DATABASE_URL": "postgres://owner:s%40cret@db:6000/shop"})
	if got, err = conn(); err != nil || got.owner.User != "owner" || got.owner.Password != "s@cret" || got.database != "shop" || got.port != 6000 {
		t.Fatalf("from DATABASE_URL: %+v %v", got, err)
	}

	// Another service's variable, resolved with references.
	h.setVars(api, map[string]string{"DATABASE_URL": "postgresql://${{db.POSTGRES_USER}}:x@db/api"})
	url := "api.DATABASE_URL"
	if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: &url}); err != nil {
		t.Fatal(err)
	}
	if got, err = conn(); err != nil || got.owner.User != "app" || got.database != "api" || got.port != 5432 {
		t.Fatalf("from api.DATABASE_URL: %+v %v", got, err)
	}
	info, err := h.c.DataInfo(h.ctx, testSystem, db)
	if err != nil || len(info.UsedBy) != 1 || info.UsedBy[0] != "api" {
		t.Fatalf("used by: %+v %v", info, err)
	}

	h.setVars(api, map[string]string{"DATABASE_URL": "postgres://u:p@neon.example.com/db"})
	if _, err := conn(); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "external databases") {
		t.Fatalf("external host: %v", err)
	}
	if info, _ := h.c.DataInfo(h.ctx, testSystem, db); info.Status != apitypes.DataUnreachable || !strings.Contains(info.Reason, "api.DATABASE_URL") {
		t.Fatalf("external host info: %+v", info)
	}

	bad := "1x"
	if _, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{DatabaseURLVariable: &bad}); CodeOf(err) != apitypes.CodeValidation {
		t.Fatalf("bad variable name: %v", err)
	}
	none := apitypes.DatabaseNone
	svc, err := h.c.UpdateDatabaseSettings(h.ctx, testSystem, db, apitypes.UpdateDatabaseSettingsRequest{Database: &none})
	if err != nil || svc.Database != apitypes.DatabaseNone || svc.DataEngine != "" || svc.DatabaseURLVariable != url {
		t.Fatalf("database none: %+v %v", svc, err)
	}
	if _, err := h.c.DataInfo(h.ctx, testSystem, db); CodeOf(err) != apitypes.CodeNotFound {
		t.Fatalf("info of a non-database: %v", err)
	}
}

func TestDataInfoWithoutAccess(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	db := h.service("db", apitypes.CreateServiceRequest{Image: "postgres:17"})
	h.deploy(db, "postgres:17")
	ss, _ := h.c.loadService(h.ctx, 1, db)
	reader, writer := h.sealedRoles(ss.svc.ID)
	if _, err := h.c.store.UpsertDataAccess(h.ctx, store.UpsertDataAccessParams{
		ServiceID: ss.svc.ID, Engine: "postgres", ServerVersion: "17.2", ReaderSecret: reader, WriterSecret: writer, SetUpAt: now(), SetUpBy: "admin@x",
	}); err != nil {
		t.Fatal(err)
	}
	// A deploy user has no access on production by default: the info
	// comes from Dock's records, without contacting the database (the
	// fake runtime has no dial target, so a probe would fail).
	deploy := h.user("dev@x", apitypes.ScopeDeploy)
	info, err := h.c.DataInfo(h.ctx, deploy, db)
	if err != nil || info.Status != apitypes.DataReady || info.ServerVersion != "17.2" || info.Access.Level != apitypes.LevelNone || info.Access.Manage {
		t.Fatalf("info: %+v %v", info, err)
	}
	if _, err := h.c.DataSchema(h.ctx, deploy, db, ""); CodeOf(err) != apitypes.CodeForbidden || !strings.Contains(err.Error(), "your groups and grants give no access in shop/production") {
		t.Fatalf("schema without access: %v", err)
	}
	if _, err := h.c.SetupData(h.ctx, deploy, db); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("setup by deploy user: %v", err)
	}
	// An admin's info probes the database; unreachable says so.
	info, err = h.c.DataInfo(h.ctx, testSystem, db)
	if err != nil || info.Status != apitypes.DataUnreachable {
		t.Fatalf("admin info: %+v %v", info, err)
	}
}

// pageEngine is a data.Engine that records how Page was called and which
// services were forgotten. Only Page, Schema, Query, SyncGrants, Redact,
// Forget and Close are implemented; Page returns next as its cursor,
// Schema the tables in schema and Query no rows.
type pageEngine struct {
	data.Engine
	mu     sync.Mutex
	calls  []data.Call
	afters []string
	paged  []string // the tables Page was asked for
	forgot []int64
	next   string
	schema []apitypes.DataTable
}

func (e *pageEngine) Page(_ context.Context, _ data.Target, c data.Call, req apitypes.DataPageRequest) (apitypes.DataPage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, c)
	e.afters = append(e.afters, req.After)
	e.paged = append(e.paged, req.Table)
	return apitypes.DataPage{Next: e.next}, nil
}

func (e *pageEngine) Schema(context.Context, data.Target, data.Call, []apitypes.DataColumnRef) (apitypes.DataSchema, error) {
	return apitypes.DataSchema{Tables: e.schema}, nil
}

func (e *pageEngine) Query(context.Context, data.Target, data.Call, apitypes.DataQueryRequest, func(apitypes.DataQueryFrame) error) (data.QueryStats, error) {
	return data.QueryStats{Outcome: apitypes.OutcomeOK}, nil
}

func (e *pageEngine) SyncGrants(context.Context, data.Target, data.Credentials, []apitypes.DataColumnRef) (string, error) {
	return "synced", nil
}

func (e *pageEngine) Kind() apitypes.DataEngine { return apitypes.EnginePostgres }

func (e *pageEngine) References(context.Context, data.Target, data.Call, apitypes.DataReferencesRequest) ([]apitypes.DataReferences, error) {
	return nil, nil
}

func (e *pageEngine) Redact(sql string) string { return pg.New().Redact(sql) }

func (e *pageEngine) RereadSchema(int64) bool { return false }

func (e *pageEngine) Forget(id int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.forgot = append(e.forgot, id)
}

func (e *pageEngine) Close() {}

// last returns the call of the last Page and how many there were.
func (e *pageEngine) last() (data.Call, int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.calls) == 0 {
		return data.Call{}, 0
	}
	return e.calls[len(e.calls)-1], len(e.calls)
}

// fakeDatabase deploys a set-up Postgres service db in shop/production on
// a pageEngine, with deploy users given read (masked) on production and
// customers.email marked sensitive.
func fakeDatabase(t *testing.T) (*harness, *pageEngine, ServiceRef, svcScope) {
	h := newHarness(t)
	// The table the tests mark email of sensitive.
	eng := &pageEngine{schema: []apitypes.DataTable{{Schema: "public", Name: "customers", Columns: []apitypes.DataColumn{{Name: "id"}, {Name: "email"}}}}}
	h.opts.DataEngines = []data.Engine{eng}
	h.restart()
	db := h.service("db", apitypes.CreateServiceRequest{Image: "postgres:17"})
	h.deploy(db, "postgres:17")
	ss, err := h.c.loadService(h.ctx, 1, db)
	if err != nil {
		t.Fatal(err)
	}
	reader, writer := h.sealedRoles(ss.svc.ID)
	if _, err := h.c.store.UpsertDataAccess(h.ctx, store.UpsertDataAccessParams{
		ServiceID: ss.svc.ID, Engine: "postgres", ServerVersion: "17.2", ReaderSecret: reader, WriterSecret: writer, SetUpAt: now(), SetUpBy: "admin@x",
	}); err != nil {
		t.Fatal(err)
	}
	// Developers read production too.
	h.grantGroup("Developers", apitypes.GrantRequest{Role: "data:read", Kinds: []string{"production"}})
	// A mark the database can't match would mask nothing: refused.
	for _, col := range []apitypes.DataColumnRef{{Schema: "public", Table: "orders", Column: "email"}, {Schema: "public", Table: "customers", Column: "mail"}} {
		if _, err := h.c.SetSensitiveColumns(h.ctx, testSystem, db, apitypes.SetSensitiveColumnsRequest{Columns: []apitypes.DataColumnRef{col}}); CodeOf(err) != apitypes.CodeValidation {
			t.Fatalf("marking %s.%s.%s: %v", col.Schema, col.Table, col.Column, err)
		}
	}
	if _, err := h.c.SetSensitiveColumns(h.ctx, testSystem, db, apitypes.SetSensitiveColumnsRequest{Columns: []apitypes.DataColumnRef{
		{Schema: "public", Table: "customers", Column: "email"},
	}}); err != nil {
		t.Fatal(err)
	}
	return h, eng, db, ss
}

// TestDataRowsBareTableName: a bare table name reads the table of that
// name, in public first, else in the one schema that has it (MySQL's
// databases); with several candidates the caller is told to name one.
func TestDataRowsBareTableName(t *testing.T) {
	t.Parallel()
	h, eng, db, _ := fakeDatabase(t)
	eng.schema = []apitypes.DataTable{{Schema: "shop", Name: "orders"}, {Schema: "a", Name: "users"}, {Schema: "public", Name: "users"},
		{Schema: "a", Name: "logs"}, {Schema: "b", Name: "logs"}}
	for _, name := range []string{"orders", "users", "x.orders"} {
		if _, err := h.c.DataRows(h.ctx, testSystem, db, apitypes.DataPageRequest{Table: name}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if want := []string{"shop.orders", "public.users", "x.orders"}; !slices.Equal(eng.paged, want) {
		t.Fatalf("paged %v, want %v", eng.paged, want)
	}
	if _, err := h.c.DataRows(h.ctx, testSystem, db, apitypes.DataPageRequest{Table: "logs"}); CodeOf(err) != apitypes.CodeValidation || !strings.Contains(err.Error(), "a.logs, b.logs") {
		t.Fatalf("an ambiguous name: %v", err)
	}
}

// TestDataCursorsSealed: callers never see the engine's cursor (it may
// hold sensitive key values), and a sealed cursor only opens for the
// caller and database it was made for.
func TestDataCursorsSealed(t *testing.T) {
	t.Parallel()
	h, eng, db, _ := fakeDatabase(t)
	eng.next = `{"c":"x","k":["secret@x.io"]}`
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	other := h.user("other@x", apitypes.ScopeDeploy)
	page, err := h.c.DataRows(h.ctx, dev, db, apitypes.DataPageRequest{Table: "public.customers"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Next == "" || strings.Contains(page.Next, "secret") || page.Next == eng.next {
		t.Fatalf("cursor: %q", page.Next)
	}
	if _, err := h.c.DataRows(h.ctx, dev, db, apitypes.DataPageRequest{Table: "public.customers", After: page.Next}); err != nil {
		t.Fatal(err)
	}
	if got := eng.afters[len(eng.afters)-1]; got != eng.next {
		t.Fatalf("the engine got cursor %q", got)
	}
	tampered := []byte(page.Next)
	tampered[len(tampered)/2] ^= 1
	for name, c := range map[string]struct {
		a     Actor
		after string
	}{
		"another caller's": {other, page.Next},
		"tampered":         {dev, string(tampered)},
		"forged":           {dev, eng.next},
	} {
		_, err := h.c.DataRows(h.ctx, c.a, db, apitypes.DataPageRequest{Table: "public.customers", After: c.after})
		if CodeOf(err) != apitypes.CodeValidation {
			t.Errorf("%s cursor: %v", name, err)
		}
	}
}

// TestDataAuditPrivacy: data events' summaries carry no values, their
// details need data access level read, and masked callers get others'
// SQL with its values redacted.
func TestDataAuditPrivacy(t *testing.T) {
	t.Parallel()
	h, _, db, _ := fakeDatabase(t)
	admin := h.user("admin@x", apitypes.ScopeAdmin)
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	viewer := h.user("viewer@x", apitypes.ScopeRead)
	const sql = "SELECT * FROM customers WHERE email = 'a@b.c'"
	for _, a := range []Actor{admin, dev} {
		stream, err := h.c.DataQuery(h.ctx, a, db, apitypes.DataQueryRequest{SQL: sql})
		if err != nil {
			t.Fatal(err)
		}
		if err := stream(h.ctx, func() {}, func(...apitypes.DataQueryFrame) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.DataRows(h.ctx, dev, db, apitypes.DataPageRequest{Table: "public.customers", Filters: []apitypes.DataFilter{
		{Column: "email", Op: apitypes.FilterEq, Value: "a@b.c"}, {Column: "id", Op: apitypes.FilterIn, Values: []string{"7", "8"}},
	}}); err != nil {
		t.Fatal(err)
	}
	evs, err := h.c.ListAudit(h.ctx, viewer, AuditFilter{Action: "data."})
	if err != nil {
		t.Fatal(err)
	}
	var queries []apitypes.AuditEvent
	for _, ev := range evs {
		if strings.Contains(ev.Summary, "a@b.c") || strings.Contains(ev.Summary, "7") {
			t.Errorf("%s summary has values: %s", ev.Action, ev.Summary)
		}
		if ev.Action == apitypes.AuditDataBrowse && ev.Summary != "browsed public.customers filter: email eq and id in" {
			t.Errorf("browse summary: %s", ev.Summary)
		}
		if ev.Action == apitypes.AuditDataQuery {
			queries = append(queries, ev)
		}
	}
	if len(queries) != 2 || !strings.HasSuffix(queries[0].Summary, "email = ?") {
		t.Fatalf("query events: %+v", queries)
	}
	byDev, byAdmin := *queries[0].DetailID, *queries[1].DetailID // newest first

	if _, err := h.c.GetAuditDetail(h.ctx, viewer, byAdmin); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("detail for data level none: %v", err)
	}
	for _, c := range []struct {
		a    Actor
		id   int64
		want string
	}{
		{admin, byAdmin, sql},
		{dev, byDev, sql},
		{dev, byAdmin, "SELECT * FROM customers WHERE email = ?"},
	} {
		d, err := h.c.GetAuditDetail(h.ctx, c.a, c.id)
		if err != nil || d.SQL != c.want {
			t.Errorf("%s reads detail %d: %q %v", c.a.Name, c.id, d.SQL, err)
		}
	}
}

// TestContainerEventForget: only the die of the container the store has
// for a release, on its own server, drops the panel's connections to the
// service; events that merely carry its labels don't.
func TestContainerEventForget(t *testing.T) {
	t.Parallel()
	h, eng, _, ss := fakeDatabase(t)
	rel, err := h.c.store.GetActiveRelease(h.ctx, ss.svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	labels := node.Labels{Project: strconv.FormatInt(ss.project.ID, 10), Environment: strconv.FormatInt(ss.env.ID, 10),
		Service: strconv.FormatInt(ss.svc.ID, 10), Release: strconv.FormatInt(rel.ID, 10)}
	forgot := func() int {
		eng.mu.Lock()
		defer eng.mu.Unlock()
		return len(eng.forgot)
	}
	before := forgot()
	h.c.onContainerEvent(h.ctx, h.c.localID, node.ContainerEvent{ContainerID: "not-the-container", Labels: labels, Action: "die"})
	h.c.onContainerEvent(h.ctx, h.c.localID+1, node.ContainerEvent{ContainerID: rel.ContainerID, Labels: labels, Action: "die"})
	if forgot() != before {
		t.Fatal("a die event that isn't the release's container dropped the connections")
	}
	h.c.onContainerEvent(h.ctx, h.c.localID, node.ContainerEvent{ContainerID: rel.ContainerID, Labels: labels, Action: "die"})
	if forgot() != before+1 || eng.forgot[len(eng.forgot)-1] != ss.svc.ID {
		t.Fatalf("the release container's die: forgot %v", eng.forgot)
	}
}

// TestDataReveal: pages mask sensitive columns even for callers with
// sensitive visible until they reveal them; a reveal is audited (once per
// caller and table per interval), and masked callers can't reveal.
func TestDataReveal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	eng := &pageEngine{schema: []apitypes.DataTable{{Schema: "public", Name: "customers", Columns: []apitypes.DataColumn{{Name: "email"}, {Name: "password_hash"}}}}}
	h.opts.DataEngines = []data.Engine{eng}
	h.restart()
	db := h.service("db", apitypes.CreateServiceRequest{Image: "postgres:17"})
	h.deploy(db, "postgres:17")
	ss, _ := h.c.loadService(h.ctx, 1, db)
	reader, writer := h.sealedRoles(ss.svc.ID)
	if _, err := h.c.store.UpsertDataAccess(h.ctx, store.UpsertDataAccessParams{
		ServiceID: ss.svc.ID, Engine: "postgres", ServerVersion: "17.2", ReaderSecret: reader, WriterSecret: writer, SetUpAt: now(), SetUpBy: "admin@x",
	}); err != nil {
		t.Fatal(err)
	}
	admin := h.user("admin@x", apitypes.ScopeAdmin)
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	viewer := h.user("viewer@x", apitypes.ScopeRead)
	// Developers read production and see its sensitive columns; Viewers
	// read it masked.
	for _, g := range []struct{ group, role string }{{"Developers", "data:read"}, {"Developers", "sensitive"}, {"Viewers", "data:read"}} {
		h.grantGroup(g.group, apitypes.GrantRequest{Role: g.role, Kinds: []string{"production"}})
	}
	dev, viewer = h.fresh(dev), h.fresh(viewer)
	if _, err := h.c.SetSensitiveColumns(h.ctx, admin, db, apitypes.SetSensitiveColumnsRequest{Columns: []apitypes.DataColumnRef{
		{Schema: "public", Table: "customers", Column: "email"}, {Schema: "public", Table: "customers", Column: "password_hash"},
	}}); err != nil {
		t.Fatal(err)
	}
	rows := func(a Actor, table string, reveal bool) error {
		_, err := h.c.DataRows(h.ctx, a, db, apitypes.DataPageRequest{Table: table, Reveal: reveal})
		return err
	}
	reveals := func() []apitypes.AuditEvent {
		evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: apitypes.AuditDataReveal})
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}

	for _, a := range []Actor{admin, dev} {
		if err := rows(a, "public.customers", false); err != nil {
			t.Fatal(err)
		}
		if call, _ := eng.last(); !call.Masked {
			t.Fatalf("%s's page without reveal is unmasked", a.Name)
		}
	}
	if len(reveals()) != 0 {
		t.Fatal("pages without reveal are audited as reveals")
	}

	if err := rows(dev, "public.customers", true); err != nil {
		t.Fatal(err)
	}
	if call, _ := eng.last(); call.Masked {
		t.Fatal("revealed page is masked")
	}
	evs := reveals()
	if len(evs) != 1 || evs[0].Actor != "dev@x" || evs[0].Summary != "revealed public.customers: email, password_hash" {
		t.Fatalf("reveal audit: %+v", evs)
	}
	// Throttled like browsing; a table without sensitive columns reveals
	// nothing to audit.
	if err := rows(dev, "public.customers", true); err != nil {
		t.Fatal(err)
	}
	if err := rows(dev, "public.orders", true); err != nil {
		t.Fatal(err)
	}
	if call, _ := eng.last(); call.Masked || len(reveals()) != 1 {
		t.Fatalf("repeat reveal: masked %v, %d events", call.Masked, len(reveals()))
	}

	_, before := eng.last()
	err := rows(viewer, "public.customers", true)
	if CodeOf(err) != apitypes.CodeForbidden || !strings.Contains(err.Error(), "needs Data panel full or Sensitive columns") || !strings.Contains(err.Error(), "your groups and grants give read, sensitive columns masked") {
		t.Fatalf("masked caller reveals: %v", err)
	}
	if _, after := eng.last(); after != before || len(reveals()) != 1 {
		t.Fatal("a refused reveal read the table or was audited")
	}
}

// sealedRoles are role passwords ("pw") sealed for a database service's
// data_access row.
func (h *harness) sealedRoles(serviceID int64) (reader, writer []byte) {
	h.t.Helper()
	key := strconv.FormatInt(serviceID, 10)
	reader, err := h.c.box.Seal([]byte("pw"), sealedDataReader.AAD(key))
	if err != nil {
		h.t.Fatal(err)
	}
	if writer, err = h.c.box.Seal([]byte("pw"), sealedDataWriter.AAD(key)); err != nil {
		h.t.Fatal(err)
	}
	return reader, writer
}

// A Redis database's sensitive key patterns redact the audit details a
// masked caller reads, as sensitive columns do: an admin's commit of
// session:1 doesn't show its value to a deploy member.
func TestRedisAuditDetailMasked(t *testing.T) {
	t.Parallel()
	h, _, _, _ := fakeDatabase(t)
	admin := h.user("admin@x", apitypes.ScopeAdmin)
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	cache := h.service("cache", apitypes.CreateServiceRequest{Image: "redis:7"})
	h.deploy(cache, "redis:7")
	ss, err := h.c.loadService(h.ctx, 1, cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.AddSensitiveKey(h.ctx, store.AddSensitiveKeyParams{ServiceID: ss.svc.ID, Pattern: "session:*"}); err != nil {
		t.Fatal(err)
	}
	dataHost{h.c}.Audit(h.ctx, panelActor(admin), &svcData{ss}, datapanel.AuditEntry{
		Action: apitypes.AuditDataCommit, Summary: "committed changeset 1",
		Detail: &datapanel.AuditDetail{SQL: "SET session:1 s3cret-token KEEPTTL", Outcome: apitypes.OutcomeOK},
	})
	evs, err := h.c.ListAudit(h.ctx, admin, AuditFilter{Action: apitypes.AuditDataCommit})
	if err != nil || len(evs) != 1 || evs[0].DetailID == nil {
		t.Fatalf("events: %+v %v", evs, err)
	}
	d, err := h.c.GetAuditDetail(h.ctx, dev, *evs[0].DetailID)
	if err != nil || strings.Contains(d.SQL, "s3cret") || strings.Contains(d.SQL, "session:1") {
		t.Fatalf("a masked caller read %q %v", d.SQL, err)
	}
}

// In a suspended org (ADR 0062) the data panel reads and changes nothing,
// admins included.
func TestSuspendedOrgDataReadOnly(t *testing.T) {
	t.Parallel()
	h, _, db, _ := fakeDatabase(t)
	op := h.operator("op@x")
	if _, err := h.c.SuspendOrg(h.ctx, op, "test", true); err != nil {
		t.Fatal(err)
	}
	admin := h.in(h.member("ada@x", map[string]apitypes.Scope{"test": apitypes.ScopeAdmin}), "test")
	if _, err := h.c.DataRows(h.ctx, admin, db, apitypes.DataPageRequest{Table: "public.customers"}); err != nil {
		t.Fatalf("a read in a suspended org: %v", err)
	}
	if _, err := h.c.SetSensitiveColumns(h.ctx, admin, db, apitypes.SetSensitiveColumnsRequest{}); err == nil {
		t.Fatal("an admin changed sensitive columns in a suspended org")
	}
	if _, err := h.c.CreateDataChangeset(h.ctx, admin, db, apitypes.DataChangesetRequest{
		Changes: []apitypes.DataChange{{Op: apitypes.DataChangeInsert, Table: "public.customers"}},
	}); err == nil {
		t.Fatal("an admin proposed a change in a suspended org")
	}
}

// An agent the organization's agent rules (or its person's setting) hold
// below full in the Data panel doesn't manage it either: it can't say
// which columns are sensitive, which is what its own masking rests on.
func TestAgentDataCapTakesManageAway(t *testing.T) {
	t.Parallel()
	h, _, db, ss := fakeDatabase(t)
	h.enforce()
	admin := h.user("ada@example.com", apitypes.ScopeAdmin)
	created, err := h.c.createToken(h.ctx, admin, apitypes.CreateTokenRequest{Name: "bot", Scope: apitypes.ScopeAdmin})
	if err != nil {
		t.Fatal(err)
	}
	// The org lets agents use the Data panel at read in production.
	if _, err := h.c.SetAgentRules(h.ctx, admin, apitypes.AgentSettings{Settings: []apitypes.AgentSetting{
		{Area: "data", Kind: "production", Level: "read"},
	}}); err != nil {
		t.Fatal(err)
	}
	bot, err := h.c.AuthenticateToken(h.ctx, created.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	var info apitypes.DataInfo
	if info.Access, err = h.c.dataPermission(h.ctx, bot, ss.envScope); err != nil {
		t.Fatal(err)
	}
	if info.Access.Level != apitypes.LevelRead || info.Access.Sensitive != apitypes.SensitiveMasked {
		t.Fatalf("the rule didn't cap the agent: %+v", info.Access)
	}
	// The cap holds for revealing...
	if _, err := h.c.DataRows(h.ctx, bot, db, apitypes.DataPageRequest{Table: "public.customers", Reveal: true}); CodeOf(err) != apitypes.CodeForbidden {
		t.Fatalf("a capped agent revealed: %v", err)
	}
	// ...and for the marks the masking rests on, and setting the panel up.
	if _, err := h.c.SetSensitiveColumns(h.ctx, bot, db, apitypes.SetSensitiveColumnsRequest{}); CodeOf(err) != apitypes.CodeForbidden {
		t.Errorf("a capped agent changed the sensitive columns: %v", err)
	}
	if info.Access.Manage {
		t.Error("a capped agent still manages the Data panel")
	}
	// The same token under no rule manages it, as an admin's does.
	if _, err := h.c.SetAgentRules(h.ctx, admin, apitypes.AgentSettings{Settings: []apitypes.AgentSetting{
		{Area: "data", Kind: "production", Level: "all"},
	}}); err != nil {
		t.Fatal(err)
	}
	if bot, err = h.c.AuthenticateToken(h.ctx, created.Secret, ""); err != nil {
		t.Fatal(err)
	}
	if free, err := h.c.dataPermission(h.ctx, bot, ss.envScope); err != nil || !free.Manage {
		t.Errorf("an admin token under no rule: %+v, %v", free, err)
	}
}

// A token's creator is the user it records by ID. Once they are no
// longer a member of the org the token gets no data access, and whoever
// holds the creator's email later doesn't stand in for them.
func TestTokenDataFollowsItsCreatorByID(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.service("db", apitypes.CreateServiceRequest{Image: "postgres:17"})
	admin := h.user("admin@x", apitypes.ScopeAdmin)
	lead := h.user("lead@x", apitypes.ScopeAdmin)
	dev := h.user("dev@x", apitypes.ScopeDeploy)
	if _, err := h.c.CreateEnvironment(h.ctx, testSystem, "shop", apitypes.CreateEnvironmentRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	es, _ := h.c.loadEnv(h.ctx, 1, EnvRef{"shop", "staging"})
	read := apitypes.GrantRequest{Role: "data:read", Kinds: []string{"other"}}

	bot := h.token(lead, apitypes.CreateTokenRequest{Name: "bot", Scope: apitypes.ScopeDeploy})
	if _, err := h.c.GrantAgent(h.ctx, admin, "bot", read); err != nil {
		t.Fatal(err)
	}
	bot = h.fresh(bot)
	if perm, err := h.c.dataPermission(h.ctx, bot, es); err != nil || perm.Level != apitypes.LevelRead {
		t.Fatalf("an admin's token: %+v %v", perm, err)
	}
	if err := h.c.RemoveMember(h.ctx, admin, lead.UserID); err != nil {
		t.Fatal(err)
	}
	perm, err := h.c.dataPermission(h.ctx, bot, es)
	if err != nil || perm.Level != apitypes.LevelNone || perm.Sensitive != apitypes.SensitiveMasked {
		t.Fatalf("its creator left the org: %+v %v", perm, err)
	}
	if last := perm.Why[len(perm.Why)-1]; last.Source != apitypes.PermissionCap || !strings.Contains(last.Detail, "lead@x is no longer a member") {
		t.Fatalf("the explanation doesn't say why: %+v", last)
	}

	// dev's token, then dev is lowered to read and an admin takes over
	// the email address the token was created under.
	devBot := h.token(dev, apitypes.CreateTokenRequest{Name: "dev-bot", Scope: apitypes.ScopeDeploy})
	if _, err := h.c.GrantAgent(h.ctx, admin, "dev-bot", read); err != nil {
		t.Fatal(err)
	}
	devBot = h.fresh(devBot)
	if perm, err := h.c.dataPermission(h.ctx, devBot, es); err != nil || perm.Level != apitypes.LevelRead {
		t.Fatalf("a developer's token: %+v %v", perm, err)
	}
	if _, err := h.c.SetMemberRole(h.ctx, admin, dev.UserID, apitypes.SetMemberRoleRequest{Role: apitypes.ScopeRead}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.ExecContext(h.ctx, "UPDATE users SET email = 'was-dev@x' WHERE id = ?", dev.UserID); err != nil {
		t.Fatal(err)
	}
	h.user("dev@x", apitypes.ScopeAdmin)
	perm, err = h.c.dataPermission(h.ctx, devBot, es)
	if err != nil || perm.Level != apitypes.LevelNone || perm.Why[len(perm.Why)-1].Source != apitypes.PermissionCap {
		t.Fatalf("capped by its creator's grants as a viewer, not by who holds the email: %+v %v", perm, err)
	}
}
