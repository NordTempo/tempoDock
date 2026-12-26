//go:build integration

package pg

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"slices"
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

// A login that goes is cleared out of every database, also when the first
// one takes all the time there is.
func TestShareClearsEveryDatabase(t *testing.T) {
	server := startServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	e := New()
	t.Cleanup(e.Close)
	connect := func(cred data.Credentials, database string) *pgx.Conn {
		t.Helper()
		at := server
		at.Database = database
		pg, err := e.connect(ctx, at, cred)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pg.Close(context.Background()) })
		return pg
	}
	login := func(name string, access data.SharedAccess) data.SharedLogin {
		return data.SharedLogin{User: name, Password: name + "-pw", Access: access, Limit: 2}
	}
	one, two, leaves := login("one_1", data.SharedOwner), login("two_2", data.SharedOwner), login("leaves_3", data.SharedWrite)
	plan := func(more ...data.SharedLogin) []data.SharedDatabase {
		return []data.SharedDatabase{{Name: "one", Logins: append(more, one)}, {Name: "two", Logins: []data.SharedLogin{two}}}
	}
	if err := e.Share(ctx, server, serverOwner, plan(leaves)); err != nil {
		t.Fatal(err)
	}

	// Both databases hold something of the login's, which a session that
	// Share can't end keeps busy until clearTime is over.
	const limit = time.Second
	usual := clearTime
	clearTime = limit
	defer func() { clearTime = usual }()
	var busy []*pgx.Conn
	for database, sql := range map[string]string{"one": "SELECT lo_create(4242)", "two": "SELECT lo_create(4242); GRANT SELECT ON LARGE OBJECT 4242 TO leaves_3"} {
		cred := map[string]data.Credentials{"one": leaves.Credentials, "two": two.Credentials}[database]
		if err := simpleExec(ctx, connect(cred, database), sql); err != nil {
			t.Fatal(err)
		}
		holder := connect(serverOwner, database)
		if err := simpleExec(ctx, holder, "BEGIN; GRANT SELECT ON LARGE OBJECT 4242 TO postgres"); err != nil {
			t.Fatal(err)
		}
		busy = append(busy, holder)
	}
	watch := connect(serverOwner, "postgres")
	released := make(chan struct{})
	go func() {
		defer close(released)
		for waits := 0; waits == 0; time.Sleep(20 * time.Millisecond) {
			if err := watch.QueryRow(ctx, "SELECT count(*) FROM pg_locks WHERE NOT granted").Scan(&waits); err != nil {
				return
			}
		}
		time.Sleep(limit)
		for _, holder := range busy {
			_ = holder.Close(context.Background())
		}
	}()
	t.Cleanup(func() { <-released })
	err := e.Share(ctx, server, serverOwner, plan())
	if !errors.Is(err, errClearLater) {
		t.Fatalf("share with a database it had no time left for: %v", err)
	}
	for range 5 {
		if err == nil {
			break
		}
		if !errors.Is(err, errClearLater) {
			t.Fatal(err)
		}
		err = e.Share(ctx, server, serverOwner, plan())
	}
	if err != nil {
		t.Fatal(err)
	}
	left, err := names(ctx, connect(serverOwner, "postgres"), "SELECT rolname::text FROM pg_roles WHERE rolname LIKE 'dock-left-%' OR rolname = 'leaves_3'")
	if err != nil || len(left) > 0 {
		t.Fatalf("the login is still there as %q, %v", left, err)
	}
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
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
	// room connects once a session that has just been closed is off its
	// login's limit: Postgres ends it after the client has gone.
	room := func(connect func() (*pgx.Conn, error)) (*pgx.Conn, error) {
		for {
			pg, err := connect()
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "53300" || ctx.Err() != nil {
				return pg, err
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	must := func(l data.SharedLogin, database string) *pgx.Conn {
		t.Helper()
		pg, err := room(func() (*pgx.Conn, error) { return open(l, database) })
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
	for _, sql := range []string{"INSERT INTO before (v) VALUES ('x')", "DELETE FROM after", "CREATE TABLE x ()", "CREATE TEMP TABLE x ()", "SELECT lo_create(0)", "SELECT lo_creat(-1)", "SELECT lo_from_bytea(0, '')"} {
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
	// So can its login by itself, though the right to is taken from it.
	for _, let := range []string{
		"GRANT CONNECT ON DATABASE ledger TO inbox_2 WITH GRANT OPTION",
		"GRANT CONNECT ON DATABASE ledger TO ledger_1 WITH GRANT OPTION; SET ROLE none; GRANT CONNECT ON DATABASE ledger TO inbox_2, docs_3, PUBLIC; SET ROLE ledger_owner; REVOKE GRANT OPTION FOR CONNECT ON DATABASE ledger FROM ledger_1 CASCADE",
		"GRANT CONNECT ON DATABASE ledger TO docs_3 WITH GRANT OPTION; GRANT CONNECT ON DATABASE ledger TO ledger_1 WITH GRANT OPTION; SET ROLE none; GRANT CONNECT ON DATABASE ledger TO inbox_2 WITH GRANT OPTION; SET ROLE ledger_owner",
	} {
		do(own, let)
		outsider := must(inbox, "ledger")
		share(first, second)
		if _, err := outsider.Exec(ctx, "SELECT 1"); err == nil {
			t.Fatalf("an outsider's session goes on after %s", let)
		}
		if _, err := open(inbox, "ledger"); err == nil {
			t.Fatalf("another project's login opens ledger after %s", let)
		}
		do(own, "SELECT * FROM before")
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
		pg, err := room(func() (*pgx.Conn, error) {
			return e.connectWith(ctx, late, ledger.Credentials, map[string]string{"post_auth_delay": "20"})
		})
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
	hold := func(role string) {
		t.Helper()
		do(theirs, fmt.Sprintf(`GRANT SELECT ON mine TO inbox_2 WITH GRANT OPTION; SET ROLE none; GRANT SELECT ON mine TO %s; SET ROLE "in-box_owner"`, role))
	}
	hold("ledger_1, ledger_owner")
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
	// It has one, too, when a login that goes left more behind than there is
	// time to clear away: that goes on the next time.
	kept, newer := next, login("ledger_10", data.SharedOwner)
	kept.Password = ""
	do(must(writer, "ledger"), "SELECT count(lo_create(0)) FROM generate_series(1, 30000)")
	granting := must(inbox, "in-box")
	do(granting, "SET ROLE none; DO $$ BEGIN FOR i IN 1..20000 LOOP EXECUTE format('GRANT SELECT ON LARGE OBJECT %s TO shop_4', lo_create(0)); END LOOP; END $$")
	_ = granting.Close(ctx)
	first.Logins = []data.SharedLogin{kept, newer}
	// little shares with little time, over and over, until all is done.
	little := func(about string, plan ...data.SharedDatabase) {
		t.Helper()
		usual, usualClear := sharedSettings["statement_timeout"], clearTime
		sharedSettings["statement_timeout"], clearTime = "1s", time.Second
		defer func() { sharedSettings["statement_timeout"], clearTime = usual, usualClear }()
		for n := range 30 {
			err := e.Share(ctx, server, serverOwner, plan)
			if n == 0 {
				_ = must(newer, "ledger").Close(ctx)
			}
			if err == nil {
				return
			}
			if failed, ok := errors.AsType[*data.SharedDatabaseError](err); !ok || failed.Database != about {
				t.Fatalf("share with much to clear away, try %d: %v", n, err)
			}
		}
		t.Fatal("what there is to clear away never gets done")
	}
	little("", first, second)
	do(must(next, "ledger"), "SET default_transaction_read_only = off; CREATE TABLE old_made (id int)")
	first.Logins = []data.SharedLogin{newer}
	share(first, second)
	if _, err := open(next, "ledger"); err == nil {
		t.Fatal("the login before a new password still opens the database")
	}
	last := must(newer, "ledger")
	do(last, "SET default_transaction_read_only = off; DROP TABLE old_made")

	postgres := server
	postgres.Database = "postgres"
	super, err := e.sharedConn(ctx, postgres, serverOwner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(context.Background()) }()
	// Another copy takes a database's place at once, with its settings, its
	// owner and what each login may do; what there was goes on beside it,
	// with rules of its own.
	do(last, `DROP TABLE IF EXISTS kept; CREATE TABLE kept (v text); INSERT INTO kept VALUES ('before'), ('hidden');
ALTER TABLE kept ENABLE ROW LEVEL SECURITY; CREATE POLICY shown ON kept TO ledger_read, ledger_write USING (v <> 'hidden')`)
	for _, set := range []string{
		`search_path = more, "it's", public`, "timezone = 'Europe/Oslo'", "default_text_search_config = 'public.mine'",
		"transaction_read_only = on", "temp_tablespaces = 'nowhere'",
	} {
		do(last, "ALTER DATABASE ledger SET "+set)
	}
	first.Logins = []data.SharedLogin{newer, reader}
	share(first, second)
	var loader *pgx.Conn
	for range 2 {
		into, role, err := e.BeginRestore(ctx, server, serverOwner, first)
		if err != nil || role != "ledger_owner" {
			t.Fatalf("begin a restore into %q as %q: %v", into, role, err)
		}
		if _, err := open(reader, into); err == nil {
			t.Fatal("a login opens what is being restored")
		}
		loader = must(newer, into)
		do(loader, `SET ROLE ledger_owner; CREATE TABLE kept (v text); INSERT INTO kept VALUES ('restored')`)
		// The second goes through; what the first left is gone by then.
	}
	do(super, "CREATE ROLE stand_in; COMMENT ON ROLE stand_in IS '"+data.RestoreMark+"'; CREATE ROLE loader IN ROLE ledger_owner; COMMENT ON ROLE loader IS '"+data.RestoreMark+"'")
	do(loader, "GRANT SELECT ON kept TO stand_in, ledger_read")
	filling := postgres
	filling.Database = "ledger" + data.RestoringSuffix
	asLoader, err := e.sharedConn(ctx, filling, serverOwner)
	if err != nil {
		t.Fatal(err)
	}
	do(asLoader, "GRANT CREATE ON SCHEMA public TO loader; SET ROLE loader; CREATE DOMAIN public.word AS text; SET ROLE ledger_owner; CREATE TABLE public.words (w public.word)")
	_ = asLoader.Close(ctx)
	do(last, "SET default_transaction_read_only = off; SET transaction_read_only = off; SELECT count(lo_create(0)) FROM generate_series(1, 30000)")
	do(last, "BEGIN; ALTER DATABASE ledger SET timezone = 'UTC'")
	// Another project gets in the way, as far as it can.
	beside := must(inbox, "in-box")
	do(beside, `GRANT SELECT (id) ON mine TO "in-box_read" WITH GRANT OPTION; CREATE FUNCTION f(int) RETURNS int LANGUAGE sql AS 'SELECT 1'; GRANT EXECUTE ON FUNCTION f TO "in-box_read" WITH GRANT OPTION`)
	inside := postgres
	inside.Database = "in-box"
	theReader, err := e.sharedConn(ctx, inside, serverOwner)
	if err != nil {
		t.Fatal(err)
	}
	do(theReader, `SET ROLE "in-box_read"; GRANT SELECT (id) ON public.mine TO stand_in; GRANT EXECUTE ON FUNCTION public.f TO stand_in`)
	_ = theReader.Close(ctx)
	do(beside, `GRANT SELECT ON mine TO stand_in; ALTER DATABASE "in-box" SET transaction_timeout = '1ms'`)
	do(super, `ALTER DATABASE "in-box" WITH ALLOW_CONNECTIONS false`)
	if err := e.FinishRestore(ctx, server, serverOwner, "ledger", "ledger_1999"); err != nil {
		t.Fatal(err)
	}
	do(beside, "SELECT * FROM mine")
	restored := func() {
		t.Helper()
		for l, as := range map[*data.SharedLogin]string{&newer: "ledger_owner", &reader: reader.User} {
			var got, path, set, role string
			pg := must(*l, "ledger")
			if err := pg.QueryRow(ctx, "SELECT v, current_user::text, current_setting('search_path'), (SELECT array_to_string(setconfig, ';') FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase WHERE d.datname = 'ledger' AND s.setrole = 0) FROM public.kept").Scan(&got, &role, &path, &set); err != nil || got != "restored" || role != as || path != `more, "it's", public` ||
				!strings.Contains(set, "TimeZone=Europe/Oslo") || !strings.Contains(set, "default_text_search_config=public.mine") || strings.Contains(set, "temp_tablespaces") {
				t.Fatalf("%s reads %q as %s with search_path %q and settings %q, %v", l.User, got, role, path, set, err)
			}
			_ = pg.Close(ctx)
			if _, err := open(*l, "ledger_1999"); err == nil {
				t.Fatalf("%s opens what was replaced", l.User)
			}
		}
	}
	restored()
	replaced, err := e.SettleRestores(ctx, server, serverOwner)
	if err != nil || !slices.Equal(replaced, []string{"ledger_1999"}) {
		t.Fatalf("replaced databases: %q, %v", replaced, err)
	}
	do(beside, `ALTER DATABASE "in-box" RESET transaction_timeout`)
	_ = beside.Close(ctx)
	old := data.SharedDatabase{Name: "ledger_1999"}
	little(old.Name, old, first, second)
	restored()
	if err := super.QueryRow(ctx, "SELECT count(*) FROM pg_roles WHERE rolname IN ('stand_in', 'loader')").Scan(&caught); err != nil || caught > 0 {
		t.Fatalf("%d of a restore's own roles are still there, %v", caught, err)
	}
	var foreign int
	if err := super.QueryRow(ctx, `SELECT count(*) FROM pg_shdepend s JOIN pg_database d ON d.oid = s.dbid JOIN pg_roles r ON r.oid = s.refobjid
WHERE d.datname = 'ledger_1999' AND r.rolname = 'ledger_owner' AND s.deptype = 'o' AND s.classid <> 'pg_default_acl'::regclass`).Scan(&foreign); err != nil || foreign > 0 {
		t.Fatalf("%d things in what was replaced belong to the restored database, %v", foreign, err)
	}
	last = must(newer, "ledger")
	do(last, "SET transaction_read_only = off; ALTER TABLE public.kept ADD x int; DROP DOMAIN public.word CASCADE")
	maker, looker := login("maker_1", data.SharedOwner), login("looker_1", data.SharedRead)
	old.Logins = []data.SharedLogin{maker, looker}
	share(first, second, old)
	var got string
	if err := must(looker, old.Name).QueryRow(ctx, "SELECT string_agg(v, ' ') FROM public.kept").Scan(&got); err != nil || got != "before" {
		t.Fatalf("a reader of what was replaced sees %q, %v", got, err)
	}
	do(must(maker, old.Name), "ALTER TABLE public.kept ADD x int")
	old.Logins = nil
	share(first, second, old)
	if err := e.DropShared(ctx, server, serverOwner, old.Name); err != nil {
		t.Fatal(err)
	}

	// What a restore replaced stays when the restored data is deleted
	// before anything else happens.
	do(last, "CREATE TABLE public.precious (v text)")
	if _, _, err := e.BeginRestore(ctx, server, serverOwner, first); err != nil {
		t.Fatal(err)
	}
	if err := e.FinishRestore(ctx, server, serverOwner, "ledger", "precious"); err != nil {
		t.Fatal(err)
	}
	last = must(newer, "ledger")

	// Deleting a database takes its roles along, whatever its settings,
	// and leaves the others.
	do(last, "SET transaction_read_only = off; ALTER DATABASE ledger WITH IS_TEMPLATE true")
	share(data.SharedDatabase{Name: "ledger"}, second)
	// One whose deletion was cut short holds up no other, and still goes.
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
	// Those the other project holds on to do nothing, until it lets go.
	const leftOver = `SELECT count(*), count(*) FILTER (WHERE rolcanlogin OR EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid)) FROM pg_roles r WHERE rolname LIKE 'dock-left-%'`
	var able int
	if err := super.QueryRow(ctx, leftOver).Scan(&caught, &able); err != nil || caught == 0 || able > 0 {
		t.Fatalf("%d roles left, %d of them able to do something, %v", caught, able, err)
	}
	do(theirs, "DROP TABLE mine; DROP FUNCTION f")
	share(second, data.SharedDatabase{Name: "precious"})
	if err := super.QueryRow(ctx, leftOver).Scan(&caught, &able); err != nil || caught > 0 {
		t.Fatalf("%d roles left that nothing names, %v", caught, err)
	}
	postgres.Database = "precious"
	what, err := e.sharedConn(ctx, postgres, serverOwner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = what.Close(context.Background()) }()
	if err := what.QueryRow(ctx, "SELECT tableowner::text FROM pg_tables WHERE tablename = 'precious'").Scan(&got); err != nil || got != "precious_owner" {
		t.Fatalf("what a restore replaced belongs to %q, %v", got, err)
	}
}
