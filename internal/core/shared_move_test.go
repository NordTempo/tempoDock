package core

import (
	"context"
	"errors"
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

func (h heldDatabase) ReadOnly(context.Context) error { h.e.say("read only " + h.database); return nil }
func (heldDatabase) End()                             {}

// A project's own Postgres moves into a shared one with its data, and back.
// What fails on the way leaves the project where it was.
func TestMoveADatabaseIntoASharedOneAndBack(t *testing.T) {
	h := newSharedHarness(t)
	web := h.app("shop")
	db := ServiceRef{"shop", "production", "db"}
	if _, err := h.c.CreateService(h.ctx, testSystem, db.Env(), apitypes.CreateServiceRequest{Name: "db", Template: apitypes.TemplatePostgres}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(db, 1, apitypes.ReleaseActive)
	h.set(web.Env(), "web", map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}, true)
	h.waitStatus(web, 2, apitypes.ReleaseActive)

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
	moveIn := func(from string) (apitypes.DatabaseConnection, error) {
		return h.c.ConnectDatabase(h.ctx, testSystem, "main", apitypes.ConnectDatabaseRequest{Project: "shop", From: from})
	}
	moveOut := func() (apitypes.DatabaseDisconnected, error) {
		return h.c.DisconnectDatabase(h.ctx, testSystem, "main", web.Env(), "", "db")
	}
	did := func(want ...string) {
		t.Helper()
		h.engine.mu.Lock()
		defer h.engine.mu.Unlock()
		if !slices.Equal(h.engine.holds, want) {
			t.Errorf("the databases: %q, want %q", h.engine.holds, want)
		}
		h.engine.holds = nil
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
	if got := h.engine.logins(h.id); got != "" || value() != "${{db.DATABASE_URL}}" {
		t.Errorf("after a deploy that fails: logins %q, DATABASE_URL %s", got, value())
	}
	did("hold app", "read only app", "writable app")

	loaded = nil
	conn, err := moveIn("db")
	if err != nil {
		t.Fatal(err)
	}
	if conn.Data != "shop" || !slices.Equal(conn.Services, []string{"web"}) || value() != "${{main.DATABASE_URL}}" || !slices.Equal(loaded, []string{dump}) {
		t.Errorf("moved in: %+v, DATABASE_URL %s, loaded %q", conn, value(), loaded)
	}
	did("hold app", "read only app")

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
