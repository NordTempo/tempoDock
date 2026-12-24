//go:build integration

package mysql

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/data"
	"github.com/NordTempo/tempoDock/internal/data/mysql/wire"
)

// Projects share a server: each login opens its own database, may do there
// what it was given and no more, and is out at once when it is removed,
// while what it made goes on.
func TestShare(t *testing.T) {
	each(t, func(t *testing.T, e *Engine, tg data.Target) {
		ctx := t.Context()
		login := func(name string, access data.SharedAccess) data.SharedLogin {
			return data.SharedLogin{User: name, Password: name + "-pw", Access: access, Limit: 2}
		}
		share := func(plan ...data.SharedDatabase) {
			t.Helper()
			if err := e.Share(ctx, tg, owner, plan); err != nil {
				t.Fatal(err)
			}
		}
		open := func(l data.SharedLogin, database string) (*conn, error) {
			c, err := e.dialWire(ctx, tg, l.Credentials, database)
			if err != nil {
				return nil, err
			}
			t.Cleanup(func() { _ = c.Close() })
			return &conn{Conn: c, dial: func(ctx context.Context) (*wire.Conn, error) { return e.dialWire(ctx, tg, owner, "") }}, nil
		}
		must := func(l data.SharedLogin, database string) *conn {
			t.Helper()
			c, err := open(l, database)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		do := func(c *conn, sql ...string) {
			t.Helper()
			for _, q := range sql {
				if err := c.exec(ctx, q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
		}
		refused := func(c *conn, sql ...string) {
			t.Helper()
			for _, q := range sql {
				err := c.exec(ctx, q)
				if denied, ok := errors.AsType[*wire.Error](err); !ok || !strings.Contains(denied.Message, "denied") {
					t.Fatalf("%s: %v, want access denied", q, err)
				}
			}
		}
		reads := func(c *conn, sql, want string) {
			t.Helper()
			if got, err := c.names(ctx, sql); err != nil || strings.Join(got, " ") != want {
				t.Fatalf("%s: %q, %v; want %q", sql, got, err, want)
			}
		}

		root := must(data.SharedLogin{Credentials: owner}, "")
		if !strings.Contains(root.Version, "MariaDB") {
			do(root, "SET GLOBAL log_bin_trust_function_creators = 1")
		}

		// As patterns, the first would let its login into the second.
		ledger, inbox := login("ledger_1", data.SharedOwner), login("inbox_2", data.SharedOwner)
		reader, writer := login("docs_3", data.SharedRead), login("shop_4", data.SharedWrite)
		first := data.SharedDatabase{Name: "my_app", Logins: []data.SharedLogin{ledger}}
		second := data.SharedDatabase{Name: "my-app", Logins: []data.SharedLogin{inbox}}
		share(first, second)
		own := must(ledger, "my_app")
		do(own, "CREATE TABLE entries (n INT)", "INSERT INTO entries VALUES (1), (2)",
			"CREATE VIEW total AS SELECT SUM(n) AS n FROM entries",
			"CREATE TABLE seen (n INT)", "CREATE TRIGGER see AFTER INSERT ON entries FOR EACH ROW INSERT INTO seen VALUES (NEW.n)")
		do(must(inbox, "my-app"), "CREATE TABLE mine (n INT)")
		for _, database := range []string{"my-app", "app", "mysql"} {
			if _, err := open(ledger, database); err == nil {
				t.Fatalf("ledger's login opens %s", database)
			}
		}
		refused(own, "SELECT * FROM `my-app`.mine", "GRANT SELECT ON my_app.* TO inbox_2", "CREATE USER friend", "CREATE DATABASE more",
			"CREATE DEFINER = root@`%` VIEW stolen AS SELECT * FROM `my-app`.mine")
		must(ledger, "my_app")
		if _, err := open(ledger, "my_app"); err == nil {
			t.Fatal("a third connection with a limit of 2")
		}
		if usage, err := e.SharedUsage(ctx, tg, owner); err != nil || usage.Open["ledger_1"] != 2 || usage.Bytes["my_app"] < 1<<14 || usage.Bytes["my-app"] < 1<<14 {
			t.Fatalf("usage: %+v, %v", usage, err)
		}

		// Two more projects on ledger's tables: one reads, one changes rows.
		first.Logins = append(first.Logins, reader, writer)
		share(first, second)
		share(first, second)
		r, w := must(reader, "my_app"), must(writer, "my_app")
		reads(r, "SELECT n FROM total", "3")
		refused(r, "INSERT INTO entries VALUES (3)", "DELETE FROM entries", "CREATE TABLE x (n INT)", "CREATE TEMPORARY TABLE x (n INT)")
		do(w, "INSERT INTO entries VALUES (3)", "UPDATE seen SET n = 4", "DELETE FROM seen")
		refused(w, "CREATE TABLE x (n INT)", "ALTER TABLE entries ADD x INT", "DROP TABLE entries", "TRUNCATE entries")

		// One that may do less from now on.
		first.Logins[2].Access = data.SharedRead
		share(first, second)
		w = must(writer, "my_app")
		reads(w, "SELECT n FROM total", "6")
		refused(w, "INSERT INTO entries VALUES (3)")

		// A new login beside the old one, which keeps its password, then in
		// its place: out at once, though a transaction of its is open. What
		// it made works on, for all.
		next := login("ledger_5", data.SharedOwner)
		kept := ledger
		kept.Password = ""
		first.Logins = []data.SharedLogin{kept, next, reader}
		share(first, second)
		must(next, "my_app")
		do(own, "BEGIN", "INSERT INTO entries VALUES (9)")
		first.Logins = []data.SharedLogin{next, reader}
		share(first, second)
		share(first, second)
		if err := own.exec(ctx, "SELECT 1"); err == nil {
			t.Fatal("a removed login's session goes on")
		}
		if _, err := open(ledger, "my_app"); err == nil {
			t.Fatal("a removed login still opens the database")
		}
		reads(must(reader, "my_app"), "SELECT n FROM total", "6")
		now := must(next, "my_app")
		do(now, "INSERT INTO entries VALUES (4)")
		reads(now, "SELECT n FROM seen", "4")

		// A table that is being made holds no other project up.
		filling := make(chan error, 1)
		go func() { filling <- now.exec(ctx, "CREATE TABLE slow AS SELECT SLEEP(8) AS n") }()
		for n := 0; ; n++ {
			busy, err := root.names(ctx, "SELECT 1 FROM information_schema.PROCESSLIST WHERE USER = 'ledger_5' AND INFO LIKE 'CREATE TABLE slow%'")
			if err != nil || n == 100 {
				t.Fatalf("the table isn't being made: %v", err)
			}
			if len(busy) > 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		share(first, second)
		asked := time.Now()
		if usage, err := e.SharedUsage(ctx, tg, owner); err != nil || usage.Open["ledger_5"] == 0 || time.Since(asked) > time.Second {
			t.Fatalf("usage after %v: %+v, %v", time.Since(asked), usage, err)
		}
		select {
		case err := <-filling:
			t.Fatalf("sharing waited for the table: %v", err)
		default:
		}
		if err := <-filling; err != nil {
			t.Fatal(err)
		}

		// The new login takes over what the old one made. Deleting a database
		// takes all its logins along and leaves the others, also when its
		// owner closed it to changes.
		const logins = "SELECT User FROM mysql.user WHERE User IN ('ledger_1', 'shop_4', 'ledger_5') ORDER BY User"
		refused(now, "ALTER VIEW total AS SELECT COUNT(*) AS n FROM entries")
		do(now, "CREATE OR REPLACE VIEW total AS SELECT COUNT(*) AS n FROM entries")
		if !strings.Contains(root.Version, "MariaDB") {
			do(now, "ALTER DATABASE my_app READ ONLY = 1")
		}
		first.Logins = nil
		share(first, second)
		reads(root, logins, "ledger_1 ledger_5 shop_4")
		gone, cancel := context.WithCancel(ctx)
		cancel()
		for range 2 {
			if err := e.DropShared(gone, tg, owner, "my_app"); err != nil {
				t.Fatal(err)
			}
		}
		reads(root, logins, "")
		reads(must(inbox, "my-app"), "SELECT COUNT(*) FROM mine", "0")
		share(second)
		if err := e.DropShared(ctx, tg, owner, "my-app"); err != nil {
			t.Fatal(err)
		}
		share()
	})
}
