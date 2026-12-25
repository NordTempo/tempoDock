// Package storetest opens migrated databases for tests quickly. The
// migrations run once per test binary; every database after that starts
// as a copy of the result. Migrating a new database takes about 130 ms,
// and 3.6 s under -race (modernc's SQLite is Go, so the race detector
// instruments all of it), which made it most of the race jobs' time; a
// copy takes about a millisecond. Only tests import it.
//
// A test binary that links this package opens every SQLite database with
// synchronous=OFF: SQLite then never waits for the disk (fsync), which
// only matters when the machine loses power, not to a test. Under -bench
// databases open as the daemon opens them, so benchmarks measure the disk.
package storetest

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/NordTempo/tempoDock/internal/store"
)

func init() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		if bench := flag.Lookup("test.bench"); bench != nil && bench.Value.String() != "" {
			return nil
		}
		_, err := conn.ExecContext(context.Background(), "PRAGMA synchronous = OFF", nil)
		return err
	})
}

// Open opens the database at path (which must not exist yet) with every
// migration applied, the test org (ID 1, slug "test", with environments
// production and staging) in it and the permission model in shadow, as on
// an install from before it. Like store.Open, the caller closes it.
func Open(t testing.TB, path string) *store.Store {
	t.Helper()
	image, err := migrated()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, image, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

var migrated = sync.OnceValues(func() ([]byte, error) {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "storetest-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	st, err := store.Open(ctx, filepath.Join(dir, "migrating.db"))
	if err != nil {
		return nil, fmt.Errorf("migrate a test database: %w", err)
	}
	defer func() { _ = st.Close() }()
	org, err := st.CreateOrg(ctx, store.CreateOrgParams{Slug: "test", Name: "test"})
	if err == nil {
		err = st.SeedOrgEnvironments(ctx, org.ID)
	}
	if err == nil {
		err = st.UpsertOrgEnvironment(ctx, store.UpsertOrgEnvironmentParams{OrgID: org.ID, Name: "staging", AnyServer: true})
	}
	if err != nil {
		return nil, fmt.Errorf("create the test org: %w", err)
	}

	if err := st.SetAccessModel(ctx, store.SetAccessModelParams{AccessModel: "shadow", UpdatedBy: "test", UpdatedAt: time.Now()}); err != nil {
		return nil, fmt.Errorf("set the test install's permission model: %w", err)
	}
	image := filepath.Join(dir, "image.db")
	if _, err := st.DB.ExecContext(ctx, "VACUUM INTO ?", image); err != nil {
		return nil, fmt.Errorf("copy the test database: %w", err)
	}
	return os.ReadFile(image)
})
