package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/shareddb"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
	"github.com/NordTempo/tempoDock/internal/store"
)

// heldDatabase is a shareEngine's data.Hold, which writes down what happens.
type heldDatabase struct {
	e        *shareEngine
	database string
}

func (e *shareEngine) say(what string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.holds = append(e.holds, what)
}

func (e *shareEngine) Hold(_ context.Context, t data.Target, _ data.Credentials) (data.Hold, error) {
	e.say("hold " + t.Database)
	return heldDatabase{e, t.Database}, nil
}

func (e *shareEngine) Writable(_ context.Context, t data.Target, _ data.Credentials) error {
	e.say("writable " + t.Database)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.err
}

func (e *shareEngine) PutRest(_ context.Context, t data.Target, as data.Credentials, rest data.Rest) error {
	for _, s := range rest.Sequences {
		e.say(fmt.Sprintf("%s goes on after %d in %s as %.5s", s.Name, s.Last, t.Database, as.User))
	}
	return nil
}

func (e *shareEngine) TrySettings(context.Context, data.Target, data.Credentials, []data.Setting) error {
	return nil
}

func (heldDatabase) Settings(context.Context) ([]data.Setting, error) { return nil, nil }

func (h heldDatabase) ReadOnly(context.Context) (data.Rest, error) {
	h.e.say("read only " + h.database)
	if h.e.readOnly != nil {
		return h.e.readOnly()
	}
	return data.Rest{}, nil
}

func (heldDatabase) End() {}

// did checks what was done with databases that move, since the last time.
func (h *sharedHarness) did(want ...string) {
	h.t.Helper()
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	if !slices.Equal(h.engine.holds, want) {
		h.t.Errorf("the databases: %q, want %q", h.engine.holds, want)
	}
	h.engine.holds = nil
}

func (h *sharedHarness) moveIn(from string) (apitypes.DatabaseConnection, error) {
	return h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "shop", From: from})
}

// movable is shop's web, which uses its own Postgres db.
func (h *sharedHarness) movable() (web, db ServiceRef) {
	h.t.Helper()
	web, db = h.app("shop"), ServiceRef{"shop", "production", "db"}
	if _, err := h.c.CreateService(h.ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: "db", Template: apitypes.TemplatePostgres}); err != nil {
		h.t.Fatal(err)
	}
	h.waitStatus(db, 1, apitypes.ReleaseActive)
	h.set(web.Env(), "web", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}, true)
	h.waitStatus(web, 2, apitypes.ReleaseActive)
	return web, db
}

// moves has the jobs of a move dump and load; load, when set, runs before a
// load ends.
func (h *sharedHarness) moves(load func()) {
	h.rt.OnJobContext(func(_ context.Context, spec node.JobSpec) (node.JobResult, error) {
		if spec.Stream == nil {
			if h.preDeploy != nil && spec.Env["DATABASE_URL"] != "" {
				h.preDeploy(spec)
			}
			return node.JobResult{}, fake.ErrDefault
		}
		if strings.Contains(spec.Name, "move_") {
			_, err := io.WriteString(spec.Stream.Stdout, "PGDMP the rows")
			return node.JobResult{}, err
		}
		_, err := io.Copy(io.Discard, spec.Stream.Stdin)
		if load != nil {
			load()
		}
		return node.JobResult{}, err
	})
}

// A project's own Postgres moves into a shared one with its data, and back.
// What fails on the way leaves the project where it was.
func TestMoveADatabaseIntoASharedOneAndBack(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web, _ := h.movable()

	const dump = "PGDMP the rows"
	var failing string
	var loaded []string
	h.rt.OnJobContext(func(ctx context.Context, spec node.JobSpec) (node.JobResult, error) {
		switch {
		case spec.Stream == nil:
			return node.JobResult{}, fake.ErrDefault
		case strings.Contains(spec.Name, "move_"):
			_, err := io.WriteString(spec.Stream.Stdout, dump)
			if failing == "dump" {
				_, _ = io.WriteString(spec.Stream.Stderr, "server closed the connection")
				return node.JobResult{ExitCode: 1}, err
			}
			return node.JobResult{}, err
		case strings.Contains(spec.Name, "import_"):
			if failing == "load" {
				return node.JobResult{ExitCode: 1, Output: "no space left"}, nil
			}
			read := make(chan string, 1)
			go func() {
				got, _ := io.ReadAll(spec.Stream.Stdin)
				read <- string(got)
			}()
			select {
			case got := <-read:
				loaded = append(loaded, got)
				return node.JobResult{}, nil
			case <-ctx.Done():
				return node.JobResult{}, ctx.Err()
			}
		}
		return node.JobResult{}, fake.ErrDefault
	})
	value := func() string { return h.revealed(web)["DATABASE_URL"] }
	moveIn, did := h.moveIn, h.did
	moveOut := func() (apitypes.DatabaseDisconnected, error) {
		return h.c.DisconnectDatabase(h.ctx, testSystem, "main", web.Env(), "", "db")
	}

	if _, err := moveIn("web"); CodeOf(err) != apitypes.CodeValidation {
		t.Errorf("move in what is no database: %v", err)
	}
	did()
	for _, failing = range []string{"dump", "load"} {
		if _, err := moveIn("db"); CodeOf(err) != apitypes.CodeConflict {
			t.Errorf("a %s that fails: %v", failing, err)
		}
		if got := h.engine.logins(h.id); got != "" || value() != "${{db.DATABASE_URL}}" {
			t.Errorf("after a %s that fails: logins %q, DATABASE_URL %s", failing, got, value())
		}
		did("hold app")
	}
	// The shared database's own container started before; web's next won't.
	failing = ""
	h.rt.FailStart(errors.New("no more memory"))
	if _, err := moveIn("db"); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "no more memory") {
		t.Errorf("a deploy that fails: %v", err)
	}
	h.rt.FailStart(nil)
	// The release that failed may have written to the copy, so that stays.
	if got := h.engine.logins(h.id); got != "shop:" || value() != "${{db.DATABASE_URL}}" {
		t.Errorf("after a deploy that fails: logins %q, DATABASE_URL %s", got, value())
	}
	if err := h.c.DeleteSharedData(h.ctx, testSystem, "main", "production", "shop"); err != nil {
		t.Fatal(err)
	}
	did("hold app", "read only app", "writable app")

	loaded = nil
	h.engine.readOnly = func() (data.Rest, error) { return data.Rest{Sequences: []data.Sequence{{Name: "ids", Last: 7}}}, nil }
	conn, err := moveIn("db")
	if err != nil {
		t.Fatal(err)
	}
	if conn.Data != "shop" || !slices.Equal(conn.Services, []string{"web"}) || value() != "${{main.DATABASE_URL}}" || !slices.Equal(loaded, []string{dump}) {
		t.Errorf("moved in: %+v, DATABASE_URL %s, loaded %q", conn, value(), loaded)
	}
	did("hold app", "read only app", "ids goes on after 7 in shop as shop_")
	h.engine.readOnly = nil

	loaded = nil
	out, err := moveOut()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Moved, []string{"web"}) || value() != "${{db.DATABASE_URL}}" || !slices.Equal(loaded, []string{dump}) || h.engine.logins(h.id) != "shop:" {
		t.Errorf("moved out: %+v, DATABASE_URL %s, loaded %q, logins %s", out, value(), loaded, h.engine.logins(h.id))
	}
	did("writable app", "hold shop", "read only shop")

	// What others use too stays.
	again := h.connect(apitypes.ConnectDatabaseRequest{Project: "shop", Service: "web", Variable: "MAIN_URL"})
	h.app("docs")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "docs", Data: again.Data})
	if _, err := moveOut(); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "other projects") {
		t.Errorf("move out what another project uses: %v", err)
	}
}

// Once a service runs on the new database, which has its writes from then
// on, there is no way back: the ones that didn't start follow.
func TestMoveADatabaseInPart(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web, db := h.movable()
	worker := ServiceRef{"shop", "production", "worker"}
	if _, err := h.c.CreateService(h.ctx, testSystem, worker.Env(), apitypes.CreateServiceRequest{Name: "worker", Image: "app:1"}); err != nil {
		t.Fatal(err)
	}
	// Both get it from a shared variable, which worker's release takes back.
	h.set(web.Env(), "", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}, false)
	h.set(worker.Env(), "worker", map[string]string{"WORKER": "1"}, false)
	if _, err := h.c.SetVariables(h.ctx, testSystem, web.Env(), apitypes.SetVariablesRequest{Service: "web", Unset: []string{"DATABASE_URL"}, Apply: true}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(web, 3, apitypes.ReleaseActive)
	h.deploy(worker, "app:1")
	h.waitStatus(worker, 1, apitypes.ReleaseActive)
	h.moves(nil)
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if s.Env["WORKER"] != "" && strings.Contains(s.Env["DATABASE_URL"], "@main:") {
			return errors.New("no table jobs")
		}
		return nil
	})
	_, err := h.moveIn("db")
	if CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "web started with main") || !strings.Contains(err.Error(), "Deploy worker again") {
		t.Fatalf("a move that one of two services didn't follow: %v", err)
	}
	h.did("hold app", "read only app")
	if got := h.engine.logins(h.id); got != "shop: owner" {
		t.Errorf("web lost its database: logins %q", got)
	}
	h.itsOwn(db)
	h.rt.FailHealthCheck(nil)
	for ref, release := range map[ServiceRef]int64{web: 5, worker: 3} {
		h.deploy(ref, "app:2")
		h.waitStatus(ref, release, apitypes.ReleaseActive)
		if spec, _ := h.rt.Spec(h.ctr(ref, release)); !strings.Contains(spec.Env["DATABASE_URL"], "@main:") {
			t.Errorf("the next deploy of %s uses %s", ref.Service, spec.Env["DATABASE_URL"])
		}
	}

	// A service that went back to a release from before runs with db.
	if _, err := h.c.Rollback(h.ctx, testSystem, worker, 1); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(worker, 4, apitypes.ReleaseActive)
	h.did()
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", web.Env(), "", "db"); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "worker") {
		t.Errorf("move out onto a database that is used: %v", err)
	}
	h.did()
}

// itsOwn checks that a move left the variables of the project's own
// Postgres alone, which refer to one another.
func (h *sharedHarness) itsOwn(db ServiceRef) {
	h.t.Helper()
	if got := h.revealed(db)["DATABASE_URL"]; !strings.Contains(got, "${{db.POSTGRES_USER}}") || strings.Contains(got, "main") {
		h.t.Errorf("db's own DATABASE_URL is %s", got)
	}
}

// A move out that no service followed is undone.
func TestMoveADatabaseOutThatFails(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web, db := h.movable()
	h.moves(nil)
	if _, err := h.moveIn("db"); err != nil {
		t.Fatal(err)
	}
	moveOut := func() error {
		_, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", web.Env(), "", "db")
		return err
	}
	h.rt.FailStart(errors.New("no more memory"))
	if err := moveOut(); CodeOf(err) != apitypes.CodeConflict {
		t.Fatalf("a move out that fails: %v", err)
	}
	h.rt.FailStart(nil)
	h.itsOwn(db)
	if got := h.revealed(web)["DATABASE_URL"]; got != "${{main.DATABASE_URL}}" {
		t.Errorf("web uses %s", got)
	}
	if err := moveOut(); err != nil {
		t.Fatal(err)
	}
	h.itsOwn(db)
}

// Until all of it is there, nothing starts with the database that data is
// copied to: what it writes would be lost.
func TestNothingUsesADatabaseStillCopiedTo(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web, _ := h.movable()
	early := func(name string) func() {
		return func() {
			_, err := h.c.SetVariables(h.ctx, testSystem, web.Env(), apitypes.SetVariablesRequest{Service: "web", Set: map[string]string{"DATABASE_URL": "${{" + name + ".DATABASE_URL}}"}, Apply: true})
			if CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "still being copied to") {
				t.Errorf("web uses %s before its data is there: %v", name, err)
			}
			if _, err := h.c.DiscardChanges(h.ctx, testSystem, web.Env(), apitypes.DiscardChangesRequest{}); err != nil {
				t.Error(err)
			}
		}
	}
	h.moves(early("main"))
	if _, err := h.moveIn("db"); err != nil {
		t.Fatal(err)
	}
	h.moves(early("db"))
	if _, err := h.c.DisconnectDatabase(h.ctx, testSystem, "main", web.Env(), "", "db"); err != nil {
		t.Fatal(err)
	}
}

// What a service wrote to the new database counts, though a deploy put it
// back on the old one before the move ended.
func TestMoveRemembersWhoWroteToTheNewDatabase(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web, db := h.movable()
	h.set(web.Env(), "", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}, false)
	if _, err := h.c.SetVariables(h.ctx, testSystem, web.Env(), apitypes.SetVariablesRequest{Service: "web", Unset: []string{"DATABASE_URL"}, Apply: true}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(web, 3, apitypes.ReleaseActive)
	for _, name := range []string{"slow", "worker"} {
		ref := ServiceRef{"shop", "production", name}
		if _, err := h.c.CreateService(h.ctx, testSystem, ref.Env(), apitypes.CreateServiceRequest{Name: name, Image: "app:1", PreDeployCommand: "migrate"}); err != nil {
			t.Fatal(err)
		}
		h.set(ref.Env(), name, map[string]string{"NAME": name}, false)
		h.deploy(ref, "app:1")
		h.waitStatus(ref, 1, apitypes.ReleaseActive)
	}
	// The newest releases are another project's, which goes in between.
	blog := h.app("blog")
	for n := int64(2); n <= 4; n++ {
		h.deploy(blog, "app:1")
		h.waitStatus(blog, n, apitypes.ReleaseActive)
	}
	if _, err := h.c.ArchiveProject(h.ctx, testSystem, "blog"); err != nil {
		t.Fatal(err)
	}
	h.engine.readOnly = func() (data.Rest, error) {
		_, err := h.c.DeleteProject(h.ctx, testSystem, "blog", apitypes.DeleteProjectRequest{Confirm: "blog"})
		return data.Rest{}, err
	}
	h.moves(nil)
	hold := make(chan struct{})
	h.rt.FailHealthCheck(func(s node.ContainerSpec) error {
		if !strings.Contains(s.Env["DATABASE_URL"], "@main:") || s.Env["NAME"] == "" {
			return nil
		}
		return errors.New("no table jobs")
	})
	h.preDeploy = func(spec node.JobSpec) {
		if spec.Env["NAME"] == "slow" {
			<-hold
		}
	}
	ended := make(chan error, 1)
	go func() {
		_, err := h.moveIn("db")
		ended <- err
	}()
	worker := ServiceRef{"shop", "production", "worker"}
	eventually(t, "the services to switch", func() bool {
		_, err := h.c.GetRelease(h.ctx, testSystem, web, 4)
		_, other := h.c.GetRelease(h.ctx, testSystem, worker, 2)
		return err == nil && other == nil
	})
	h.waitStatus(web, 4, apitypes.ReleaseActive)
	h.waitStatus(worker, 2, apitypes.ReleaseFailed)
	h.deploy(web, "app:2")
	h.waitStatus(web, 5, apitypes.ReleaseActive)
	if spec, _ := h.rt.Spec(h.ctr(web, 5)); !strings.Contains(spec.Env["DATABASE_URL"], "@db:") {
		t.Fatalf("web's deploy during the move uses %s", spec.Env["DATABASE_URL"])
	}
	close(hold)
	if err := <-ended; CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "web started with main") {
		t.Fatalf("a move after which web went back: %v", err)
	}
	h.did("hold app", "read only app")
	if got := h.engine.logins(h.id); got != "shop: owner" {
		t.Errorf("what web wrote is on its own: logins %q", got)
	}
	h.itsOwn(db)
}

// A move that Dock's end cut short is undone when it starts again.
func TestMoveOutlivesDock(t *testing.T) {
	t.Parallel()
	for _, during := range []string{"the copy", "the switch"} {
		t.Run(during, func(t *testing.T) {
			h := newSharedHarness(t)
			web, _ := h.movable()
			var down atomic.Bool
			var tries atomic.Int64
			down.Store(true)
			at, goOn := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(goOn) })
			stop := func() { close(at); <-goOn }
			if during == "the copy" {
				h.moves(stop)
				h.engine.drop = func() {
					var err error
					if down.Load() {
						err = errors.New("not reachable")
					}
					h.engine.fail(err)
					tries.Add(1)
				}
			} else {
				h.moves(nil)
				h.engine.readOnly = func() (data.Rest, error) { stop(); return data.Rest{}, nil }
			}
			go func(c *Core) {
				_, _ = c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "shop", From: "db"})
			}(h.c)
			<-at
			if _, err := h.moveIn("db"); CodeOf(err) != apitypes.CodeConflict {
				t.Errorf("move what is moving: %v", err)
			}
			// A process that died brings no database up to date any more.
			h.c.cancel()
			_ = h.c.shared.Sync(h.c.ctx, h.id)
			h.crash()
			if during == "the copy" {
				// The new database can't be deleted before Dock stops again.
				h.until("a try to delete the copy", func() bool { return tries.Load() > 0 })
				h.c.Close()
				down.Store(false)
				h.c = h.start()
			}
			want, gone, does := "", []string{"shop"}, []string{"hold app"}
			if during == "the switch" {
				want, gone, does = "shop:", nil, append(does, "read only app", "writable app")
			}
			t.Cleanup(func() {
				if t.Failed() {
					moves, err := h.store.ListDatabaseMoves(h.ctx)
					t.Logf("moves %+v, %v; logins %q, deleted %q", moves, err, h.engine.logins(h.id), h.engine.deleted())
				}
			})
			eventually(t, during+" is undone", func() bool {
				moves, err := h.store.ListDatabaseMoves(h.ctx)
				return err == nil && len(moves) == 0 && h.engine.logins(h.id) == want && slices.Equal(h.engine.deleted(), gone)
			})
			h.did(does...)
			if got := h.revealed(web)["DATABASE_URL"]; got != "${{db.DATABASE_URL}}" {
				t.Errorf("web uses %s", got)
			}
			h.until("the delete to be in Activity", func() bool {
				evs, err := h.c.ListAudit(h.ctx, testSystem, AuditFilter{Action: "database.delete_data"})
				return err == nil && len(evs) == len(gone)
			})
		})
	}
}

// A failed move whose undo can't be saved stays open until it can.
func TestMoveWhoseUndoFails(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	h.movable()
	h.rt.OnJobContext(func(_ context.Context, spec node.JobSpec) (node.JobResult, error) {
		if spec.Stream == nil {
			return node.JobResult{}, fake.ErrDefault
		}
		return node.JobResult{ExitCode: 1}, nil
	})
	h.exec("CREATE TRIGGER stuck BEFORE DELETE ON database_connections BEGIN SELECT RAISE(ABORT, 'the disk is full'); END")
	if _, err := h.moveIn("db"); CodeOf(err) != apitypes.CodeConflict {
		t.Errorf("a move that fails: %v", err)
	}
	if moves, err := h.store.ListDatabaseMoves(h.ctx); err != nil || len(moves) != 1 {
		t.Errorf("the move was forgotten: %+v, %v", moves, err)
	}
	h.exec("DROP TRIGGER stuck")
	h.until("the move to be undone", func() bool {
		moves, err := h.store.ListDatabaseMoves(h.ctx)
		return err == nil && len(moves) == 0 && h.engine.logins(h.id) == "" && slices.Equal(h.engine.deleted(), []string{"shop"})
	})
}

// What someone restores where a failed move's copy was is theirs.
func TestFailedMoveKeepsWhatIsBeingRestored(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	h.app("shop")
	h.connect(apitypes.ConnectDatabaseRequest{Project: "shop"})
	main, err := h.c.loadService(h.ctx, testSystem.OrgID, h.db)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := h.store.ListDatabaseConnections(h.ctx, h.id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v, %v", rows, err)
	}
	if _, err := h.c.shared.Restore(h.ctx, main.public(), "shop", func(context.Context, string, string) error {
		if err := h.c.shared.Discard(h.ctx, main.public(), rows[0].DatabaseConnection, "shop"); CodeOf(err) != apitypes.CodeConflict {
			t.Errorf("discard what is being restored: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if ended, err := h.store.ListEndedPreviewDatabases(h.ctx); err != nil || len(ended) != 0 {
		t.Errorf("the restored data is to be deleted: %+v, %v", ended, err)
	}
}

// Dock deletes what it still has to, never a newer database that got the
// name meanwhile.
func TestDeletingLaterKeepsNewerData(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	main, err := h.c.loadService(h.ctx, testSystem.OrgID, h.db)
	if err != nil {
		t.Fatal(err)
	}
	connect := func(project, want string) store.DatabaseConnection {
		es, err := h.c.loadEnv(h.ctx, testSystem.OrgID, EnvRef{project, "production"})
		if err != nil {
			t.Error(err)
			return store.DatabaseConnection{}
		}
		conn, err := h.c.shared.Connect(h.ctx, main.public(), es.public(), shareddb.Request{})
		if err != nil {
			t.Error(err)
			return conn
		}
		if row, err := h.c.connectionRow(h.ctx, conn); err != nil || row.Data != want {
			t.Errorf("%s got the database %q, %v, want %s", project, row.Data, err, want)
		}
		return conn
	}
	for _, p := range []string{"alpha", "beta", "gamma"} {
		if _, err := h.c.CreateProject(h.ctx, testSystem, apitypes.CreateProjectRequest{Name: p}); err != nil {
			t.Fatal(err)
		}
		if err := h.c.shared.Disconnect(h.ctx, main.public(), connect(p, p)); err != nil {
			t.Fatal(err)
		}
	}
	var drops atomic.Int64
	h.engine.drop = func() {
		switch drops.Add(1) {
		case 1: // alpha
			if err := h.c.DeleteSharedData(h.ctx, testSystem, "main", "", "alpha"); CodeOf(err) != apitypes.CodeConflict {
				t.Errorf("delete what is being deleted: %v", err)
			}
			if err := h.c.DeleteSharedData(h.ctx, testSystem, "main", "", "beta"); err != nil {
				t.Error(err)
			}
			connect("beta", "beta")
		case 3: // gamma, which is still there
			connect("gamma", "gamma_production")
		}
	}
	h.exec("UPDATE shared_databases SET preview = 1")
	if err := h.c.shared.Sync(h.ctx, h.id); err != nil {
		t.Fatal(err)
	}
	h.until("all three to be deleted", func() bool { return len(h.engine.deleted()) == 3 })
	if got := h.engine.deleted(); !slices.Equal(got, []string{"beta", "alpha", "gamma"}) {
		t.Errorf("deleted %q", got)
	}
	if got := h.engine.logins(h.id); got != "beta: owner, gamma_production: owner" {
		t.Errorf("logins %q", got)
	}
}

// A move whose database was archived before Dock could go back to it ends
// too, and keeps both.
func TestMoveOutlivesItsDatabase(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	_, db := h.movable()
	h.moves(nil)
	h.engine.readOnly = func() (data.Rest, error) {
		if _, err := h.c.ArchiveService(h.ctx, testSystem, db); err != nil {
			t.Error(err)
		}
		h.engine.fail(errors.New("not running"))
		return data.Rest{}, errors.New("the lock was lost")
	}
	if _, err := h.moveIn("db"); err == nil {
		t.Fatal("moved a database that was archived")
	}
	eventually(t, "the move ends", func() bool {
		moves, err := h.store.ListDatabaseMoves(h.ctx)
		return err == nil && len(moves) == 0
	})
	if got := h.engine.logins(h.id); got != "shop: owner" {
		t.Errorf("logins %q", got)
	}
}

// What would keep using the old database stops a move, and what is wrong
// with another project's database doesn't.
func TestMoveADatabaseWhoseAddressIsWrittenOut(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web, _ := h.movable()
	h.moves(nil)
	release := int64(2)
	for key, value := range map[string]string{
		"OTHER_URL": "postgres://postgres:${{db.POSTGRES_PASSWORD}}@db:5432/app",
		"PGHOST":    "db",
		"DSN":       "host=db user=postgres password=${{db.POSTGRES_PASSWORD}}",
	} {
		h.set(web.Env(), "web", map[string]string{key: value}, true)
		h.waitStatus(web, release+1, apitypes.ReleaseActive)
		if _, err := h.moveIn("db"); CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "web."+key) {
			t.Errorf("with %s=%s: %v", key, value, err)
		}
		if _, err := h.c.SetVariables(h.ctx, testSystem, web.Env(), apitypes.SetVariablesRequest{Service: "web", Unset: []string{key}, Apply: true}); err != nil {
			t.Fatal(err)
		}
		h.waitStatus(web, release+2, apitypes.ReleaseActive)
		release += 2
	}
	h.did()
	h.engine.others = &data.SharedDatabaseError{Database: "docs", Err: errors.New("closed by its owner")}
	if _, err := h.moveIn("db"); err != nil {
		t.Errorf("move in beside a database that is broken: %v", err)
	}
}

// A project's own Postgres may have the shared one's name.
func TestMoveADatabaseWithTheSharedOnesName(t *testing.T) {
	t.Parallel()
	h := newSharedHarness(t)
	web, own := h.app("shop"), ServiceRef{"shop", "production", "main"}
	if _, err := h.c.CreateService(h.ctx, testSystem, own.Env(), apitypes.CreateServiceRequest{Name: "main", Template: apitypes.TemplatePostgres}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(own, 1, apitypes.ReleaseActive)
	h.set(web.Env(), "web", map[string]string{"DATABASE_URL": "${{main.DATABASE_URL}}"}, true)
	h.waitStatus(web, 2, apitypes.ReleaseActive)
	h.moves(nil)
	if _, err := h.moveIn("main"); err != nil {
		t.Fatal(err)
	}
	if got := h.revealed(web)["DATABASE_URL"]; got != "${{main-shop.DATABASE_URL}}" {
		t.Errorf("web uses %s", got)
	}
}
