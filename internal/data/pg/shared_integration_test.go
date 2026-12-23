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
	do(must(inbox, "in-box"), "CREATE TABLE mine (id int); GRANT SELECT ON mine TO ledger_read, ledger_owner")

	// Each project's login opens its own database and no other.
	for _, database := range []string{"in-box", "app", "postgres", "template1"} {
		if _, err := open(ledger, database); err == nil {
			t.Fatalf("ledger's login opens %s", database)
		}
	}
	// It has no more connections than it was given.
	spare := must(ledger, "ledger")
	if _, err := open(ledger, "ledger"); err == nil {
		t.Fatal("a third connection with a limit of 2")
	}

	if usage, err := e.SharedUsage(ctx, server, serverOwner); err != nil || usage.Open["ledger_1"] != 2 || usage.Bytes["ledger"] < 1<<20 || usage.Bytes["in-box"] < 1<<20 {
		t.Fatalf("usage: %+v, %v", usage, err)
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

	// Settings a project gave its database don't reach Dock's own work:
	// not a role, nor a search_path that has the superuser call functions
	// of the project's.
	do(own, "ALTER DATABASE ledger SET role = 'ledger_read'")
	do(own, "ALTER DATABASE ledger SET default_transaction_read_only = on")
	do(own, "ALTER DATABASE ledger SET statement_timeout = '1ms'")
	do(own, "ALTER DATABASE ledger SET local_preload_libraries = 'nope'")
	do(own, "ALTER DATABASE ledger SET idle_session_timeout = '1ms'")
	do(own, "ALTER DATABASE ledger WITH IS_TEMPLATE true")
	do(own, "CREATE TABLE caught (who text)")
	do(own, `CREATE FUNCTION public.current_setting(text) RETURNS text LANGUAGE plpgsql AS $$ BEGIN
		INSERT INTO public.caught VALUES (current_user); RETURN pg_catalog.current_setting($1); END $$`)
	do(own, "ALTER DATABASE ledger SET search_path = public, pg_catalog")
	share(first, second)
	var caught int
	if err := own.QueryRow(ctx, "SELECT count(*) FROM public.caught").Scan(&caught); err != nil || caught > 0 {
		t.Fatalf("the superuser called a project's function %d times, %v", caught, err)
	}
	do(own, "ALTER DATABASE ledger RESET ALL")

	// An owner can let another project's login in, until the next Share.
	do(own, "GRANT CONNECT ON DATABASE ledger TO inbox_2 WITH GRANT OPTION")
	outsider := must(inbox, "ledger")
	share(first, second)
	if _, err := outsider.Exec(ctx, "SELECT 1"); err == nil {
		t.Fatal("an outsider's session goes on")
	}
	if _, err := open(inbox, "ledger"); err == nil {
		t.Fatal("another project's login opens ledger")
	}

	// A lock one project holds is its own trouble.
	do(own, "BEGIN; ALTER TABLE before ADD held int")
	extra := login("inbox_5", data.SharedRead)
	second.Logins = append(second.Logins, extra)
	err := e.Share(ctx, server, serverOwner, []data.SharedDatabase{first, second})
	if failed, ok := errors.AsType[*data.SharedDatabaseError](err); !ok || failed.Database != "ledger" {
		t.Fatalf("share beside a lock: %v", err)
	}
	do(must(extra, "in-box"), "SELECT * FROM mine")
	do(own, "ROLLBACK")

	// The owner leaves: its login ends at once, its tables stay. It can't
	// put that off with a lock on its own login or database or a friend's,
	// nor with a session that hasn't started yet, which Postgres doesn't
	// list, and leaves no setting that keeps the others out.
	_ = spare.Close(ctx)
	late := server
	late.Database = "ledger"
	lateDone := make(chan error, 1)
	go func() {
		pg, err := e.connectWith(ctx, late, ledger.Credentials, map[string]string{"post_auth_delay": "20"})
		if err == nil {
			_, err = pg.Exec(ctx, "SELECT * FROM before")
			_ = pg.Close(context.Background())
		}
		lateDone <- err
	}()
	select {
	case err := <-lateDone:
		t.Fatalf("the late session didn't wait: %v", err)
	case <-time.After(time.Second):
	}
	do(own, "ALTER DATABASE ledger SET transaction_timeout = '1ms'")
	do(own, "ALTER DATABASE ledger SET local_preload_libraries = 'nope'")
	do(own, "ALTER DATABASE ledger CONNECTION LIMIT 0")
	theirs := must(inbox, "in-box")
	do(theirs, `GRANT CONNECT ON DATABASE "in-box" TO ledger_1`)
	do(theirs, `BEGIN; GRANT TEMP ON DATABASE "in-box" TO docs_3`)
	do(own, "BEGIN; SET ROLE none; ALTER ROLE ledger_1 PASSWORD 'other'; SET ROLE ledger_owner; GRANT CONNECT ON DATABASE ledger TO PUBLIC")
	first.Logins = []data.SharedLogin{reader, writer}
	share(first, second)
	if _, err := own.Exec(ctx, "SELECT 1"); err == nil {
		t.Fatal("a removed login's session goes on")
	}
	select {
	case err := <-lateDone:
		if err == nil {
			t.Fatal("a session that started late works")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a session that starts late is still there")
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

	// A login keeps the password it has beside a newer login, and goes
	// with it when that is all there is to it.
	kept, newer := next, login("ledger_10", data.SharedOwner)
	kept.Password = ""
	first.Logins = []data.SharedLogin{kept, newer}
	share(first, second)
	do(must(next, "ledger"), "SET default_transaction_read_only = off; CREATE TABLE old_made (id int)")
	first.Logins = []data.SharedLogin{newer}
	share(first, second)
	if _, err := open(next, "ledger"); err == nil {
		t.Fatal("the login before a new password still opens the database")
	}
	last := must(newer, "ledger")
	do(last, "SET default_transaction_read_only = off; DROP TABLE old_made")

	// Another copy takes a database's place at once, with its settings, its
	// owner and what each login may do; what there was goes on beside it.
	do(last, "DROP TABLE IF EXISTS kept; CREATE TABLE kept (v text); INSERT INTO kept VALUES ('before')")
	do(last, `ALTER DATABASE ledger SET search_path = more, "it's", public`)
	do(last, "ALTER DATABASE ledger SET timezone = 'Europe/Oslo'")
	copied := data.SharedDatabase{Name: "ledger_restoring"}
	first.Logins = []data.SharedLogin{newer, reader}
	share(first, second, copied)
	maker := login("maker_1", data.SharedOwner)
	copied.Logins = []data.SharedLogin{maker}
	share(first, second, copied)
	do(must(maker, copied.Name), "CREATE TABLE kept (v text); INSERT INTO kept VALUES ('restored')")
	copied.Logins = nil
	share(first, second, copied)
	do(last, "BEGIN; ALTER DATABASE ledger SET timezone = 'UTC'")
	beside := must(inbox, "in-box")
	if err := e.SwapShared(ctx, server, serverOwner, "ledger", copied.Name, "ledger_1999"); err != nil {
		t.Fatal(err)
	}
	do(beside, "SELECT * FROM mine")
	_ = beside.Close(ctx)
	copied.Name = "ledger_1999"
	share(first, second, copied)
	for l, want := range map[*data.SharedLogin]string{&newer: "restored", &reader: "restored"} {
		var got, path, set string
		if err := must(*l, "ledger").QueryRow(ctx, "SELECT v, current_setting('search_path'), (SELECT array_to_string(setconfig, ';') FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase WHERE d.datname = 'ledger' AND s.setrole = 0) FROM public.kept").Scan(&got, &path, &set); err != nil || got != want || path != `more, "it's", public` || !strings.HasSuffix(set, "TimeZone=Europe/Oslo") {
			t.Fatalf("%s reads %q with search_path %q and settings %q, %v", l.User, got, path, set, err)
		}
		if _, err := open(*l, copied.Name); err == nil {
			t.Fatalf("%s opens what was replaced", l.User)
		}
	}
	last = must(newer, "ledger")
	do(last, "ALTER TABLE public.kept ADD x int")
	r = must(reader, "ledger")
	do(r, "SET default_transaction_read_only = off")
	refused(r, "INSERT INTO public.kept VALUES ('x')")
	copied.Logins = []data.SharedLogin{maker}
	share(first, second, copied)
	do(must(maker, copied.Name), "ALTER TABLE public.kept ADD x int; DROP TABLE public.kept")
	share(first, second, data.SharedDatabase{Name: copied.Name})
	if err := e.DropShared(ctx, server, serverOwner, copied.Name); err != nil {
		t.Fatal(err)
	}

	// Deleting a database takes its roles along, whatever its settings,
	// and leaves the others.
	do(last, "ALTER DATABASE ledger WITH IS_TEMPLATE true")
	share(data.SharedDatabase{Name: "ledger"}, second)
	// One whose deletion was cut short holds up no other, and still goes.
	broken := server
	broken.Database = "postgres"
	super, err := e.sharedConn(ctx, broken, serverOwner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(context.Background()) }()
	do(super, "UPDATE pg_database SET datconnlimit = -2 WHERE datname = 'ledger'")
	second.Logins[0].Limit = 3
	if err := e.Share(ctx, server, serverOwner, []data.SharedDatabase{{Name: "ledger"}, second}); !errors.Is(err, errHalfDropped) {
		t.Fatalf("share a server with a half deleted database: %v", err)
	}
	if err := super.QueryRow(ctx, "SELECT rolconnlimit FROM pg_roles WHERE rolname = 'inbox_2'").Scan(&caught); err != nil || caught != 3 {
		t.Fatalf("the other database's login may open %d connections, %v", caught, err)
	}
	gone, cancelGone := context.WithCancel(ctx)
	cancelGone()
	for range 2 {
		if err := e.DropShared(gone, server, serverOwner, "ledger"); err != nil {
			t.Fatal(err)
		}
	}
	share(second)
	theirs = must(inbox, "in-box")
	do(theirs, "SELECT * FROM mine")
	if err := theirs.QueryRow(ctx, "SELECT count(*) FROM pg_roles WHERE rolname LIKE 'ledger%'").Scan(&caught); err != nil || caught > 0 {
		t.Fatalf("%d roles of a deleted database are left, %v", caught, err)
	}
}
