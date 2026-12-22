package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A query is prepared once, on first use, also when several goroutines
// run it at once, and a transaction runs the same statement.
func TestStatementsPreparedOnFirstUse(t *testing.T) {
	f := newDataFixture(t)
	ctx := context.Background()
	if n := len(f.s.stmts.m); n == 0 {
		t.Fatal("the fixture ran no query")
	}
	before := len(f.s.stmts.m)
	if _, ok := f.s.stmts.m[listOrgMembers]; ok {
		t.Fatal("ListOrgMembers prepared before its first use")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := f.s.ListOrgMembers(ctx, ListOrgMembersParams{OrgID: f.project.OrgID}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	first := f.s.stmts.m[listOrgMembers]
	if first == nil || len(f.s.stmts.m) != before+1 {
		t.Fatalf("statements = %d (was %d), ListOrgMembers %v", len(f.s.stmts.m), before, first)
	}
	if err := f.s.Tx(ctx, func(q *Queries) error {
		_, err := q.ListOrgMembers(ctx, ListOrgMembersParams{OrgID: f.project.OrgID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if f.s.stmts.m[listOrgMembers] != first || len(f.s.stmts.m) != before+1 {
		t.Error("the transaction prepared the query again")
	}
}

// allConnectionsInUse waits until the pool has no connection left.
func (f *dataFixture) allConnectionsInUse() error {
	for deadline := time.Now().Add(5 * time.Second); f.s.DB.Stats().InUse < poolSize; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			return fmt.Errorf("connections in use: %d, want %d", f.s.DB.Stats().InUse, poolSize)
		}
	}
	return nil
}

// Transactions waiting for the write lock hold every connection; one that
// runs a query for the first time mustn't need another to prepare it, or
// it waits until busy_timeout (10 s) fails the others.
func TestFirstUseInATransactionNeedsNoSecondConnection(t *testing.T) {
	f := newDataFixture(t)
	ctx := context.Background()
	locked := make(chan struct{})
	var wg sync.WaitGroup
	start := time.Now()
	wg.Go(func() {
		if err := f.s.Tx(ctx, func(q *Queries) error {
			close(locked)
			// Let the others take every other connection, waiting in BEGIN.
			if err := f.allConnectionsInUse(); err != nil {
				return err
			}
			_, err := q.CountOtherOrgAdmins(ctx, CountOtherOrgAdminsParams{OrgID: f.project.OrgID, UserID: 1})
			return err
		}); err != nil {
			t.Error(err)
		}
	})
	<-locked
	for range poolSize - 1 {
		wg.Go(func() {
			if err := f.s.Tx(ctx, func(*Queries) error { return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the transactions took %s", took)
	}
}

// Two goroutines can prepare the same query at once, and only one of the
// statements is used. Keeping the other must not wait for the connection it
// was prepared on: that one is back in the pool, where a transaction may
// hold it for as long as it waits for the write lock.
func TestSecondPrepareOfAQueryDoesNotWait(t *testing.T) {
	f := newDataFixture(t)
	ctx := t.Context()
	first, err := f.s.stmts.get(ctx, listOrgMembers)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	locked, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	wg.Go(func() {
		if err := f.s.Tx(ctx, func(*Queries) error { close(locked); <-release; return nil }); err != nil {
			t.Error(err)
		}
	})
	<-locked
	second, err := f.s.DB.PrepareContext(ctx, listOrgMembers)
	if err != nil {
		t.Fatal(err)
	}
	for range poolSize - 1 {
		wg.Go(func() {
			if err := f.s.Tx(ctx, func(*Queries) error { return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	if err := f.allConnectionsInUse(); err != nil {
		t.Fatal(err)
	}
	kept := make(chan *sql.Stmt, 1)
	go func() {
		st, _ := f.s.stmts.keep(listOrgMembers, second)
		kept <- st
	}()
	select {
	case st := <-kept:
		if st != first {
			t.Error("the second statement replaced the first")
		}
	case <-time.After(2 * time.Second):
		t.Error("keeping the first statement waited for the second's connection")
	}
}

// Callers that all use a query for the first time at once leave no more
// spare statements than there are connections.
func TestFirstUseByManyKeepsFewSpares(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newDataFixture(t)
		var held []*sql.Conn
		for range poolSize {
			c, err := f.s.DB.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, c)
		}
		var wg sync.WaitGroup
		for range 10 * poolSize {
			wg.Go(func() {
				if _, err := f.s.stmts.get(t.Context(), listOrgMembers); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		for _, c := range held {
			_ = c.Close()
		}
		wg.Wait()
		if n := len(f.s.stmts.spare); n >= poolSize {
			t.Errorf("%d spare statements, want fewer than %d", n, poolSize)
		}
	})
}

// Close waits for the prepare a transaction left running in the
// background: nothing opens a connection after it, which would make
// SQLite's -wal and -shm files again beside a database that is closed
// (a test's directory then failed to be removed, "directory not empty").
func TestCloseWaitsForBackgroundPrepares(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dock.db")
	st, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Tx(t.Context(), func(q *Queries) error {
		_, err := q.ListOrgMembers(t.Context(), ListOrgMembersParams{OrgID: 1})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if n := st.DB.Stats().OpenConnections; n != 0 {
		t.Errorf("%d connections open after Close", n)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after Close: %v", filepath.Base(path)+suffix, err)
		}
	}
}
