package store

import (
	"strings"
	"testing"
)

// What uptime checks read and write goes through an index: the check
// leads uptime_stats' key, rollups and trims go by time, incidents by
// alert key, uptime events by check and kind. Grouping sorts a bounded set (a service's checks, an hour's
// minute rows), so only scans of growing tables and sorts for ORDER BY
// fail. The scheduler's list (ListUptimeSchedule) reads every check on
// purpose, and its protected domains (ListProtectedDomains) every protected
// service, each one's domains through the index.
func TestUptimeQueryPlans(t *testing.T) {
	f := newDataFixture(t)
	for _, tc := range []struct {
		name, sql string
		args      []any
		want      string
	}{
		{"GetUptimeCheck", getUptimeCheck, []any{1}, "uptime_checks USING INTEGER PRIMARY KEY"},
		{"ListServiceUptimeChecks", listServiceUptimeChecks, []any{1}, "uptime_checks_service"},
		{"RollupUptimeHour", rollupUptimeHour, []any{3600, 7200}, "uptime_stats_time (res=? AND at>? AND at<?)"},
		{"PruneUptimeStats", pruneUptimeStats, []any{60, 3600}, "uptime_stats_time (res=? AND at<?)"},
		{"UptimeTotals", uptimeTotals, []any{1, 2, 3, 1, 0}, "s USING PRIMARY KEY (check_id=?)"},
		{"UptimeSeries", uptimeSeries, []any{1, 0}, "s USING PRIMARY KEY (check_id=? AND res=? AND at>?)"},
		{"UptimeProjectSummary", uptimeProjectSummary, []any{0, 1}, "s USING PRIMARY KEY (check_id=? AND res=? AND at>?)"},
		{"ListProtectedDomains", listProtectedDomains, nil, "domains USING INDEX domains_service (service_id=?)"},
		{"ListCheckPaths", listCheckPaths, nil, "own USING INTEGER PRIMARY KEY (rowid=?)"},
		{"ListUptimeIncidents", listUptimeIncidents, []any{1, 5}, "alerts USING INDEX alerts_key (key=?)"},
		{"ListOutsideUptimeChecks", listOutsideUptimeChecks, []any{1}, "uptime_checks_org (org_id=?)"},
		{"DeleteEnvironmentUptimeChecks", deleteEnvironmentUptimeChecks, []any{1}, "uptime_checks_service"},
		{"OutsideUptimeTotals", outsideUptimeTotals, []any{1, 2, 3, 1, 0}, "s USING PRIMARY KEY (check_id=?)"},
		{"OutsideUptimeSeries", outsideUptimeSeries, []any{1, 0}, "s USING PRIMARY KEY (check_id=? AND res=? AND at>?)"},
		{"ListOutsideUptimeIncidents", listOutsideUptimeIncidents, []any{1, 5}, "alerts USING INDEX alerts_key (key=?)"},
		{"ListOutsideUptimeUses", listOutsideUptimeUses, []any{1}, "status_sources_check (check_id=?)"},
		{"StatusPageOutages", statusPageOutages, []any{"2026-01-01", 1}, "e USING INDEX uptime_events_check (check_id=? AND kind=?)"},
		{"OpenUptimeDown", openUptimeDown, []any{1, "2026-01-01", "", "", 1}, "uptime_events USING INDEX uptime_events_check (check_id=? AND kind=?)"},
		{"EndUptimeDowns", endUptimeDowns, []any{"2026-01-01", 1}, "uptime_events USING INDEX uptime_events_check (check_id=? AND kind=? AND started_at<?)"},
		{"PruneUptimeEvents", pruneUptimeEvents, []any{"2026-01-01", "2026-01-01"}, "uptime_events_ended (ended_at<?)"},
		{"ListUptimeEvents", listUptimeEvents, []any{1, 10}, "ev USING INDEX uptime_events_check (check_id=? AND kind=?)"},
		{"ListOutsideUptimeEvents", listOutsideUptimeEvents, []any{1, 10}, "ev USING INDEX uptime_events_check (check_id=? AND kind=?)"},
	} {
		rows, err := f.s.DB.Query("EXPLAIN QUERY PLAN "+tc.sql, tc.args...)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		all := strings.Join(plan, "; ")
		t.Logf("%s: %s", tc.name, all)
		if !strings.Contains(all, tc.want) || strings.Contains(all, "SCAN uptime_stats") || strings.Contains(all, "SCAN m") ||
			strings.Contains(all+";", "SCAN s;") || strings.Contains(all, "SCAN s ") || strings.Contains(all, "SCAN alerts") || strings.Contains(all, "SCAN uptime_events") || strings.Contains(all, "SCAN ev") || strings.Contains(all, "FOR ORDER BY") {
			t.Errorf("%s: %s, want %s", tc.name, all, tc.want)
		}
	}
}

// Checks left by closed previews go; an open preview's and an archived
// service's (its history shows on status pages) stay.
func TestClosedPreviewUptimeChecksMigration(t *testing.T) {
	check := `INSERT INTO uptime_checks (id, service_id, url, expect_status, interval_s, timeout_ms, created_at, created_by) VALUES `
	path := openBefore(t, "_closed_preview_uptime_checks.sql",
		`INSERT INTO orgs (id, slug, name) VALUES (1, 'one', 'One')`,
		`INSERT INTO servers (id, name, local, accepts_production, accepts_non_production) VALUES (1, 'local', 1, 1, 1)`,
		`INSERT INTO projects (id, org_id, name) VALUES (1, 1, 'shop')`,
		`INSERT INTO environments (id, project_id, name, server_id, archived_at) VALUES (1, 1, 'staging', 1, NULL), (2, 1, 'pr-1~2', 1, '2026-12-01'), (3, 1, 'pr-2', 1, NULL)`,
		`INSERT INTO previews (project_id, environment_id, base_environment_id, repo, number, head_branch, head_sha, pr_updated_at, created_at, updated_at, closed_at)
		   VALUES (1, 2, 1, 'acme/shop', 1, 'fix', 'a', '2026-12-01', '2026-12-01', '2026-12-01', '2026-12-01'), (1, 3, 1, 'acme/shop', 2, 'fix', 'a', '2026-12-01', '2026-12-01', '2026-12-01', NULL)`,
		`INSERT INTO services (id, environment_id, name, image, archived_at) VALUES (1, 1, 'web', 'app:1', '2026-12-01'), (2, 2, 'web', 'app:1', '2026-12-01'), (3, 3, 'web', 'app:1', NULL)`,
		check+`(1, 1, 'https://a.example.com/', 200, 60, 10000, '2026-12-01', 'a'), (2, 2, 'https://b.example.com/', 200, 60, 10000, '2026-12-01', 'a'), (3, 3, 'https://c.example.com/', 200, 60, 10000, '2026-12-01', 'a')`,
	)
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var left string
	if err := s.DB.QueryRow(`SELECT group_concat(id) FROM (SELECT id FROM uptime_checks ORDER BY id)`).Scan(&left); err != nil || left != "1,3" {
		t.Fatalf("checks left: %s, %v; want 1,3", left, err)
	}
}
