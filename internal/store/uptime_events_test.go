package store

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// Migration 0144 turns the uptime_down alerts of existing checks into
// down events, from opening until the condition cleared (or, from before
// alerts settled, until resolved), open while neither, so status pages
// recolour their history at once. Other alerts and removed checks' are
// left out, and existing checks take the new settings' defaults.
func TestMigrationDownsFromAlerts(t *testing.T) {
	ctx := context.Background()
	path := openBefore(t, "_uptime_confirmed_downtime.sql",
		`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One')`,
		`INSERT INTO servers (id, name, local, accepts_production, accepts_non_production) VALUES (1, 'local', 1, 1, 1)`,
		`INSERT INTO projects (id, org_id, name) VALUES (1, 1, 'shop')`,
		`INSERT INTO environments (id, project_id, name, server_id) VALUES (1, 1, 'production', 1)`,
		`INSERT INTO services (id, environment_id, name, image) VALUES (1, 1, 'web', 'app:1')`,
		`INSERT INTO uptime_checks (id, service_id, url, expect_status, interval_s, timeout_ms, created_at, created_by)
		 VALUES (7, 1, 'https://shop.example.com/', 200, 60, 10000, '2026-11-01 10:00:00+00:00', 'a')`,
		`INSERT INTO alerts (key, kind, severity, title, opened_at, updated_at, cleared_at, resolved_at) VALUES
		 ('uptime:7', 'uptime_down', 'critical', 'down', '2026-11-20 10:00:00+00:00', '2026-11-20 10:00:00+00:00', '2026-11-20 10:03:00+00:00', '2026-11-20 10:13:00+00:00'),
		 ('uptime:7', 'uptime_down', 'critical', 'down', '2026-11-21 10:00:00+00:00', '2026-11-21 10:00:00+00:00', NULL, '2026-11-21 10:02:00+00:00'),
		 ('uptime:7', 'uptime_down', 'critical', 'down', '2026-11-22 10:00:00+00:00', '2026-11-22 10:00:00+00:00', NULL, NULL),
		 ('uptime:8', 'uptime_down', 'critical', 'down', '2026-11-22 10:00:00+00:00', '2026-11-22 10:00:00+00:00', NULL, NULL),
		 ('health:1', 'unhealthy', 'warning', 'unhealthy', '2026-11-22 10:00:00+00:00', '2026-11-22 10:00:00+00:00', NULL, NULL)`,
	)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	rows, err := s.DB.QueryContext(ctx, `SELECT check_id, kind, started_at, ended_at FROM uptime_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var id int64
		var kind string
		var start time.Time
		var end sql.NullTime
		if err := rows.Scan(&id, &kind, &start, &end); err != nil {
			t.Fatal(err)
		}
		e := kind + " " + start.UTC().Format(time.DateTime) + " to "
		if end.Valid {
			e += end.Time.UTC().Format(time.DateTime)
		}
		got = append(got, e)
		if id != 7 {
			t.Errorf("an event of check %d", id)
		}
	}
	want := []string{
		"down 2026-11-20 10:00:00 to 2026-11-20 10:03:00",
		"down 2026-11-21 10:00:00 to 2026-11-21 10:02:00",
		"down 2026-11-22 10:00:00 to ",
	}
	if len(got) != len(want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %q, want %q", i, got[i], want[i])
		}
	}
	c, err := s.GetUptimeCheck(ctx, 7)
	if err != nil || c.Failures != 3 || c.RetryS != 20 || c.SlowMs != 0 || !c.Confirm {
		t.Fatalf("check = %+v, %v; want the defaults", c, err)
	}
}
