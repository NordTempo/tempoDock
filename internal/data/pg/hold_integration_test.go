//go:build integration

package pg

import (
	"context"
	"testing"
	"time"

	"github.com/NordTempo/tempoDock/internal/data"
)

// Writing to a database that is held waits, and is refused once it is read
// only, for the logins of a shared one too, until it is writable again.
func TestHold(t *testing.T) {
	server := startServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	e := New()
	t.Cleanup(e.Close)
	login := data.SharedLogin{User: "shop_1", Password: "pw", Access: data.SharedOwner, Limit: 5}
	if err := e.Share(ctx, server, serverOwner, []data.SharedDatabase{{Name: "shop", Logins: []data.SharedLogin{login}}}); err != nil {
		t.Fatal(err)
	}
	for database, as := range map[string]data.Credentials{"shop": login.Credentials, "app": serverOwner} {
		at := server
		at.Database = database
		do := func(sql string) error {
			pg, err := e.connect(ctx, at, as)
			if err != nil {
				return err
			}
			defer func() { _ = pg.Close(context.Background()) }()
			_, err = pg.Exec(ctx, sql)
			return err
		}
		must := func(sql string) {
			t.Helper()
			if err := do(sql); err != nil {
				t.Fatalf("%s: %s: %v", database, sql, err)
			}
		}
		must("CREATE TABLE t (n int)")
		held := func() data.Hold {
			t.Helper()
			h, err := e.Hold(ctx, at, serverOwner)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(h.End)
			return h
		}
		h := held()
		must("SELECT * FROM t")
		waiting := make(chan error, 1)
		go func() { waiting <- do("INSERT INTO t VALUES (1)") }()
		select {
		case err := <-waiting:
			t.Fatalf("%s: a write didn't wait: %v", database, err)
		case <-time.After(500 * time.Millisecond):
		}
		if err := h.ReadOnly(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-waiting; err == nil {
			t.Fatalf("%s: a write that waited went through", database)
		}
		h.End()
		must("SELECT * FROM t")
		if err := do("INSERT INTO t VALUES (1)"); err == nil {
			t.Fatalf("%s: read only, and written to", database)
		}
		if err := e.Writable(ctx, at, serverOwner); err != nil {
			t.Fatal(err)
		}
		must("INSERT INTO t VALUES (1)")

		h = held()
		must("CREATE TABLE late (n int)")
		if err := h.ReadOnly(ctx); err == nil {
			t.Fatalf("%s: a table that isn't in the copy went unseen", database)
		}
		h.End()
		if err := e.Writable(ctx, at, serverOwner); err != nil {
			t.Fatal(err)
		}
	}
}
