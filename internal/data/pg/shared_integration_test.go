//go:build integration

package pg

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/NordTempo/tempoDock/internal/data"
)

// startServer runs a Postgres of the test's own: sharing one closes its
// databases to everyone else.
func startServer(t *testing.T) data.Target {
	t.Helper()
	name := fmt.Sprintf("dock-pgshared-%d", time.Now().UnixNano())
	if out, err := exec.Command("docker", "run", "-d", "--rm", "--name", name, "-e", "POSTGRES_PASSWORD="+ownerPassword, "-e", "POSTGRES_DB=app",
		"-p", "127.0.0.1::5432", "postgres:17-alpine").CombinedOutput(); err != nil {
		t.Fatalf("start postgres: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", name).Run() })
	out, err := exec.Command("docker", "port", name, "5432/tcp").Output()
	if err != nil {
		t.Fatal(err)
	}
	addr, _, _ := strings.Cut(string(out), "\n")
	server := data.Target{ServiceID: 1, Database: "app", Dial: func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}}
	for range 100 {
		// Its first start restarts once it is set up: ready twice in a row.
		if ready(server) {
			time.Sleep(500 * time.Millisecond)
			if ready(server) {
				return server
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("postgres didn't start")
	return server
}

func ready(t data.Target) bool {
	pg, err := New().connect(context.Background(), t, serverOwner)
	if err != nil {
		return false
	}
	return pg.Close(context.Background()) == nil
}

var serverOwner = data.Credentials{User: "postgres", Password: ownerPassword}

func TestShare(t *testing.T) {
	server := startServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	e := New()
	t.Cleanup(e.Close)

	login := func(name string, access data.SharedAccess) data.SharedLogin {
		return data.SharedLogin{User: name, Password: name + "-pw", Access: access, Limit: 2}
	}
	share := func(plan ...data.SharedDatabase) {
		t.Helper()
		if err := e.Share(ctx, server, serverOwner, plan); err != nil {
			t.Fatal(err)
		}
	}
	open := func(l data.SharedLogin, database string) (*pgx.Conn, error) {
		at := server
		at.Database = database
		pg, err := e.connect(ctx, at, l.Credentials)
		if err == nil {
			t.Cleanup(func() { _ = pg.Close(context.Background()) })
		}
		return pg, err
	}
	must := func(l data.SharedLogin, database string) *pgx.Conn {
		t.Helper()
		pg, err := open(l, database)
		if err != nil {
			t.Fatal(err)
		}
		return pg
	}
	do := func(pg *pgx.Conn, sql string) {
		t.Helper()
		if _, err := pg.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	refused := func(pg *pgx.Conn, sql string) {
		t.Helper()
		_, err := pg.Exec(ctx, sql)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
			t.Fatalf("%s: %v, want permission denied", sql, err)
		}
	}

	ledger, inbox, reader, writer := login("ledger_1", data.SharedOwner), login("inbox_2", data.SharedOwner), login("docs_3", data.SharedRead), login("shop_4", data.SharedWrite)
	first := data.SharedDatabase{Name: "ledger", Logins: []data.SharedLogin{ledger}}
	second := data.SharedDatabase{Name: "in-box", Logins: []data.SharedLogin{inbox}}
	share(first, second)
	own := must(ledger, "ledger")
	do(own, "CREATE TABLE before (id serial PRIMARY KEY, v text); INSERT INTO before (v) VALUES ('a')")
	do(own, "CREATE SCHEMA more; CREATE TABLE more.t (id int)")
	do(must(inbox, "in-box"), "CREATE TABLE mine (id int)")

	// Each project's login opens its own database and no other.
	for _, database := range []string{"in-box", "app", "postgres", "template1"} {
		if _, err := open(ledger, database); err == nil {
			t.Fatalf("ledger's login opens %s", database)
		}
	}
	// It has no more connections than it was given.
	must(ledger, "ledger")
	if _, err := open(ledger, "ledger"); err == nil {
		t.Fatal("a third connection with a limit of 2")
	}

	// Two more projects on ledger's tables: one reads, one changes rows.
	first.Logins = append(first.Logins, reader, writer)
	share(first, second)
	share(first, second)
	do(own, "CREATE TABLE after (id serial PRIMARY KEY, v text)")
	r, w := must(reader, "ledger"), must(writer, "ledger")
	do(r, "SELECT * FROM before, after, more.t")
	do(r, "SET default_transaction_read_only = off")
	for _, sql := range []string{"INSERT INTO before (v) VALUES ('x')", "DELETE FROM after", "CREATE TABLE x ()", "CREATE TEMP TABLE x ()"} {
		refused(r, sql)
	}
	do(w, "INSERT INTO before (v) VALUES ('b')")
	do(w, "INSERT INTO after (v) VALUES ('b')")
	do(w, "DELETE FROM more.t")
	for _, sql := range []string{"CREATE TABLE x ()", "ALTER TABLE before ADD x int", "DROP TABLE after", "TRUNCATE before", "SET ROLE ledger_owner"} {
		refused(w, sql)
	}

	// Settings a project gave its database don't reach Dock's own work.
	do(own, "ALTER DATABASE ledger SET role = 'ledger_read'")
	do(own, "ALTER DATABASE ledger SET default_transaction_read_only = on")

	// The owner leaves: its login ends at once, its tables stay.
	first.Logins = []data.SharedLogin{reader, writer}
	share(first, second)
	if _, err := own.Exec(ctx, "SELECT 1"); err == nil {
		t.Fatal("a removed login's session goes on")
	}
	if _, err := open(ledger, "ledger"); err == nil {
		t.Fatal("a removed login still opens the database")
	}
	do(must(reader, "ledger"), "SELECT * FROM before, after")

	// Whoever owns it next has all of it.
	next := login("ledger_9", data.SharedOwner)
	first.Logins = append(first.Logins, next)
	share(first, second)
	do(must(next, "ledger"), "SET default_transaction_read_only = off; ALTER TABLE before ADD x int; DROP TABLE after")
}
