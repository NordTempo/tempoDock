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

// A change PostgreSQL refuses says why to who made it, and leaves neither
// the row nor what was typed in the server's log.
func TestRefusedChangesStayOutOfTheLog(t *testing.T) {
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
INSERT INTO people VALUES (1, 'stored-email-1', 30, 'stored-ssn-1'), (2, 'stored-email-2', 40, 'stored-ssn-2')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pg, err := connect(context.Background(), tg, owner); err == nil {
			_ = simpleExec(context.Background(), pg, "DROP TABLE people")
			_ = pg.Close(context.Background())
		}
	})

	for _, reach := range []struct {
		name string
		run  func() error
	}{
		{"set up", func() error {
			_, err := e.Setup(ctx, tg, owner, tg.Reader, tg.Writer)
			return err
		}},
		{"set up before", func() error {
			_, err := e.SyncGrants(ctx, tg, owner, nil)
			return err
		}},
	} {
		t.Run(reach.name, func(t *testing.T) {
			if err := simpleExec(ctx, pg, "ALTER ROLE dock_writer RESET log_min_messages"); err != nil {
				t.Fatal(err)
			}
			e.Forget(tg.ServiceID)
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
			for line := range strings.SplitSeq(serverLog(ctx, t, pg), "\n") {
				for _, value := range []string{"stored-", "typed-age", "-987654"} {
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
