package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/node"
	"github.com/NordTempo/tempoDock/internal/node/fake"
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
	return nil
}

func (e *shareEngine) PutRest(_ context.Context, t data.Target, as data.Credentials, rest data.Rest) error {
	for _, s := range rest.Sequences {
		e.say(fmt.Sprintf("%s goes on after %d in %s as %.5s", s.Name, s.Last, t.Database, as.User))
	}
	return nil
}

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
	h := newSharedHarness(t)
	web, _ := h.movable()
	worker := ServiceRef{"shop", "production", "worker"}
	if _, err := h.c.CreateService(h.ctx, testSystem, worker.Env(), apitypes.CreateServiceRequest{Name: "worker", Image: "app:1"}); err != nil {
		t.Fatal(err)
	}
	h.set(worker.Env(), "worker", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}", "WORKER": "1"}, true)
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
	if CodeOf(err) != apitypes.CodeConflict || !strings.Contains(err.Error(), "web runs on main now") || !strings.Contains(err.Error(), "of worker") {
		t.Fatalf("a move that one of two services didn't follow: %v", err)
	}
	h.did("hold app", "read only app")
	if got := h.engine.logins(h.id); got != "shop: owner" || h.revealed(web)["DATABASE_URL"] != "${{main.DATABASE_URL}}" {
		t.Errorf("web lost its database: logins %q, DATABASE_URL %s", got, h.revealed(web)["DATABASE_URL"])
	}
	h.rt.FailHealthCheck(nil)
	if _, err := h.c.ApplyChanges(h.ctx, testSystem, worker.Env()); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(worker, 3, apitypes.ReleaseActive)
	if got := h.revealed(worker)["DATABASE_URL"]; got != "${{main.DATABASE_URL}}" {
		t.Errorf("worker follows with %s", got)
	}
}

// A move that Dock's end cut short is undone when it starts again.
func TestMoveOutlivesDock(t *testing.T) {
	for _, during := range []string{"the copy", "the switch"} {
		t.Run(during, func(t *testing.T) {
			h := newSharedHarness(t)
			web, _ := h.movable()
			at, goOn := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(goOn) })
			stop := func() { close(at); <-goOn }
			if during == "the copy" {
				h.moves(stop)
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
			h.crash()
			want, does := "", []string{"hold app"}
			if during == "the switch" {
				want, does = "shop:", append(does, "read only app", "writable app")
			}
			eventually(t, during+" is undone", func() bool {
				moves, err := h.store.ListDatabaseMoves(h.ctx)
				return err == nil && len(moves) == 0 && h.engine.logins(h.id) == want
			})
			h.did(does...)
			if got := h.revealed(web)["DATABASE_URL"]; got != "${{db.DATABASE_URL}}" {
				t.Errorf("web uses %s", got)
			}
		})
	}
}

// What would keep using the old database stops a move, and what is wrong
// with another project's database doesn't.
func TestMoveADatabaseWhoseAddressIsWrittenOut(t *testing.T) {
	h := newSharedHarness(t)
	web, _ := h.movable()
	h.moves(nil)
	release := int64(2)
	for key, value := range map[string]string{
		"OTHER_URL": "postgres://postgres:${{db.POSTGRES_PASSWORD}}@db:5432/app",
		"PGHOST":    "db",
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
