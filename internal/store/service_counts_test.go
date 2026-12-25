package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// PurgeServiceCounts empties every table of deleted services, over several
// batches, and touches no row of one that exists, archived or not. Cut
// short, or with a table that fails, it says so and the next run finishes.
func TestPurgeServiceCounts(t *testing.T) {
	ctx := t.Context()
	st := openTest(t)
	for _, q := range []string{
		`INSERT INTO servers (id, name, local) VALUES (1, 'local', 1)`,
		`INSERT INTO projects (id, org_id, name) VALUES (1, 1, 'shop')`,
		`INSERT INTO environments (id, project_id, name, server_id) VALUES (1, 1, 'production', 1)`,
		`INSERT INTO services (id, environment_id, name, archived_at) VALUES (2, 1, 'web', NULL), (4, 1, 'old', '2026-12-01 00:00:00')`,
	} {
		if _, err := st.DB.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const each = purgeBatch + 1
	for _, c := range serviceCounts {
		// Every column a number; the primary key's differ by row. Deleted
		// service 1 takes two batches, 3 and the ones kept have a row.
		var cols, values string
		if err := st.DB.QueryRowContext(ctx, `SELECT group_concat(name, ', '), group_concat(CASE name WHEN 'service_id' THEN 's.value' ELSE 'n.value' END, ', ')
			FROM pragma_table_info(?)`, c.table).Scan(&cols, &values); err != nil {
			t.Fatal(err)
		}
		q := fmt.Sprintf(`INSERT OR IGNORE INTO %s (%s) SELECT %s FROM json_each('[1,2,3,4]') s, generate n WHERE s.value = 1 OR n.value = 1`, c.table, cols, values)
		q = `WITH RECURSIVE generate (value) AS (SELECT 1 UNION ALL SELECT value + 1 FROM generate WHERE value < ?) ` + q
		if _, err := st.DB.ExecContext(ctx, q, each); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	left := func() (gone, kept int) {
		for _, c := range serviceCounts {
			var g, k int
			if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE service_id NOT IN (2, 4)), count(*) FILTER (WHERE service_id IN (2, 4)) FROM `+c.table).Scan(&g, &k); err != nil {
				t.Fatal(err)
			}
			gone, kept = gone+g, kept+k
		}
		return gone, kept
	}
	gone, kept := left()
	if gone < 6*each || kept != 2*len(serviceCounts) {
		t.Fatalf("seeded %d and %d rows", gone, kept)
	}
	// Stopped once its first batch is in.
	stopped, stop := context.WithCancel(ctx)
	go func() {
		defer stop()
		for n := each; n == each; {
			if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM traffic_stats WHERE service_id = 1`).Scan(&n); err != nil {
				return
			}
		}
	}()
	_, err := st.PurgeServiceCounts(stopped)
	was := gone
	if gone, _ = left(); !errors.Is(err, context.Canceled) || gone == 0 || gone > was-purgeBatch {
		t.Errorf("a stopped purge = %v; %d of %d rows left", err, gone, was)
	}

	if _, err := st.DB.ExecContext(ctx, `CREATE TRIGGER broken BEFORE DELETE ON traffic_paths BEGIN SELECT raise(ABORT, 'broken'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = st.PurgeServiceCounts(ctx)
	if gone, _ = left(); err == nil || !strings.Contains(err.Error(), "purge traffic_paths") || gone != each+1 {
		t.Errorf("a purge with a broken table = %v; %d rows left, want only that table's %d", err, gone, each+1)
	}
	if _, err := st.DB.ExecContext(ctx, `DROP TRIGGER broken`); err != nil {
		t.Fatal(err)
	}
	n, err := st.PurgeServiceCounts(ctx)
	if g, k := left(); err != nil || n != int64(gone) || g != 0 || k != kept {
		t.Errorf("purged %d of %d rows (%v); left %d deleted services' and %d of the others' %d", n, gone, err, g, k, kept)
	}
	if n, err := st.PurgeServiceCounts(ctx); n != 0 || err != nil {
		t.Errorf("a second purge = %d, %v", n, err)
	}
}

// Each batch seeks its service's rows, so it costs the same however large
// the table is.
func TestPurgeServiceCountsPlan(t *testing.T) {
	st := openTest(t)
	for _, c := range serviceCounts {
		if plan := queryPlan(t, st, purgeStatement(c.table, c.key), 1, purgeBatch); strings.Contains(plan, "SCAN "+c.table) {
			t.Errorf("purging %s scans it: %s", c.table, plan)
		}
	}
}
