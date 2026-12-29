//go:build integration

package pg

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

// A change PostgreSQL refuses and SQL that fails say why to who ran them,
// and leave neither the row nor what was typed in the server's log.
func TestErrorsStayOutOfTheLog(t *testing.T) {
	ctx := ctxT(t)
	e := newEngine(t)
	tg := target(1)
	tg.ReaderMasked = data.Credentials{User: string(data.RoleReaderMasked), Password: "masked-pw"}
	pg, err := connect(ctx, tg, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pg.Close(ctx) }()
	if err := simpleExec(ctx, pg, `CREATE TABLE people (id int PRIMARY KEY, email text NOT NULL UNIQUE, age int CHECK (age > 0), ssn text,
  boss int REFERENCES people DEFERRABLE INITIALLY DEFERRED);
INSERT INTO people VALUES (1, 'stored-email-1', 30, 'stored-ssn-1'), (2, 'stored-email-2', 40, 'stored-ssn-2');
CREATE FUNCTION people_stop() RETURNS bool LANGUAGE sql AS 'SELECT pg_terminate_backend(pg_backend_pid())'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pg, err := connect(context.Background(), tg, owner); err == nil {
			_ = simpleExec(context.Background(), pg, "DROP TABLE people; DROP FUNCTION people_stop")
			_ = pg.Close(context.Background())
		}
	})

	if _, err := e.Setup(ctx, tg, owner, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
	sensitive := []apitypes.DataColumnRef{{Schema: "public", Table: "people", Column: "ssn"}}
	if _, err := e.SyncGrants(ctx, tg, owner, sensitive); err != nil {
		t.Fatal(err)
	}

	for _, reach := range []struct {
		name string
		run  func() error
	}{
		{"set up", func() error {
			_, err := e.Setup(ctx, tg, owner, tg.Reader, tg.Writer)
			return err
		}},
		{"set up before", func() error {
			_, err := e.SyncGrants(ctx, tg, owner, sensitive)
			return err
		}},
	} {
		t.Run(reach.name, func(t *testing.T) {
			for _, role := range []data.Role{data.RoleReader, data.RoleWriter, data.RoleReaderMasked} {
				if err := simpleExec(ctx, pg, "ALTER ROLE "+string(role)+" RESET log_min_messages; ALTER ROLE "+string(role)+" RESET log_min_error_statement"); err != nil {
					t.Fatal(err)
				}
			}
			// What is connected already doesn't keep logging either.
			e.Forget(tg.ServiceID)
			query := func(call data.Call, sql string) (last apitypes.DataQueryFrame) {
				t.Helper()
				if _, err := e.Query(ctx, tg, call, apitypes.DataQueryRequest{SQL: sql}, func(f apitypes.DataQueryFrame) error {
					last = f
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				return last
			}
			readers := []data.Call{{}, {Masked: true, Sensitive: sensitive}}
			for _, call := range readers {
				query(call, "SELECT 1")
			}
			if err := reach.run(); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct{ column, old, to, want string }{
				{"email", "stored-email-1", "", `null value in column "email"`},
				{"email", "stored-email-1", "stored-email-2", `unique constraint "people_email_key"`},
				{"age", "30", "-987654", `check constraint "people_age_check"`},
				{"age", "30", "typed-age", `invalid input syntax for type integer`},
				{"boss", "", "-987654", `foreign key constraint "people_boss_fkey"`},
			} {
				value := func(v string) *string {
					if v == "" {
						return nil
					}
					return &v
				}
				res, err := e.Commit(ctx, tg, data.Call{}, []apitypes.DataChange{{
					Op: apitypes.DataChangeUpdate, Table: "public.people", Key: map[string]string{"id": "1"},
					Old: map[string]*string{tc.column: value(tc.old)}, New: map[string]*string{tc.column: value(tc.to)},
				}})
				if err != nil || len(res.Conflicts) != 1 || !strings.Contains(res.Conflicts[0].Message, tc.want) {
					t.Errorf("%s to %q: %+v %v, want %q", tc.column, tc.to, res.Conflicts, err, tc.want)
				}
			}
			for _, call := range readers {
				if f := query(call, "SELECT email::int FROM people WHERE email <> 'typed-email'"); f.Error == nil || f.Error.Message != `invalid input syntax for type integer: "stored-email-1"` {
					t.Errorf("SQL that fails on a stored value, masked %t: %+v", call.Masked, f)
				}
				if f := query(call, "SELECT 'typed-end', people_stop()"); f.Error == nil {
					t.Errorf("SQL whose session is ended, masked %t: %+v", call.Masked, f)
				}
			}
			for line := range strings.SplitSeq(serverLog(ctx, t, pg), "\n") {
				for _, value := range []string{"stored-", "typed-", "-987654"} {
					if strings.Contains(line, value) {
						t.Errorf("the server's log holds %q: %s", value, line)
					}
				}
			}
		})
	}
}

// An owner that isn't a superuser can't choose what the server logs; the
// roles are set up and synced all the same.
func TestSetupByAnOwnerWithoutSuperuser(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tg, e := startServer(t), newEngine(t)
	pg, err := connect(ctx, tg, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pg.Close(ctx) }()
	if err := simpleExec(ctx, pg, "CREATE ROLE plain LOGIN CREATEROLE PASSWORD 'plain-pw'; ALTER DATABASE app OWNER TO plain"); err != nil {
		t.Fatal(err)
	}
	logins := target(1)
	tg.Reader, tg.Writer, tg.ReaderMasked = logins.Reader, logins.Writer, data.Credentials{User: string(data.RoleReaderMasked), Password: "masked-pw"}
	plain := data.Credentials{User: "plain", Password: "plain-pw"}
	if _, err := e.Setup(ctx, tg, plain, tg.Reader, tg.Writer); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SyncGrants(ctx, tg, plain, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Status(ctx, tg); err != nil {
		t.Fatal(err)
	}
}

// serverLog returns what the shared server has logged until now.
func serverLog(ctx context.Context, t *testing.T, pg *pgx.Conn) string {
	t.Helper()
	mark := fmt.Sprintf("read until %d", time.Now().UnixNano())
	if err := simpleExec(ctx, pg, "DO $$ BEGIN RAISE LOG '"+mark+"'; END $$"); err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		out, err := exec.CommandContext(ctx, "docker", "logs", pgName).CombinedOutput()
		if err != nil {
			t.Fatalf("docker logs: %v: %s", err, out)
		}
		if before, _, ok := strings.Cut(string(out), mark); ok {
			return before
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the server's log never showed the mark")
	return ""
}
