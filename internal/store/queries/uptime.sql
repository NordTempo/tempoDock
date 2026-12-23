-- Uptime checks (ADR 0055).

-- name: CreateUptimeCheck :one
-- A service's check (service_id) or an organization's outside check
-- (org_id), never both.
INSERT INTO uptime_checks (service_id, org_id, url, expect_status, interval_s, timeout_ms, created_at, created_by, auto,
  failures, retry_s, slow_ms, confirm)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetUptimeCheck :one
SELECT * FROM uptime_checks WHERE id = +?;

-- name: UpdateUptimeCheck :one
-- A check's settings, changed in place.
UPDATE uptime_checks SET interval_s = ?, expect_status = ?, timeout_ms = ?, failures = ?, retry_s = ?, slow_ms = ?, confirm = ?
WHERE id = +?
RETURNING *;

-- name: DeleteUptimeCheck :exec
-- Its statistics go with it (ON DELETE CASCADE).
DELETE FROM uptime_checks WHERE id = +?;

-- name: ListServiceUptimeChecks :many
SELECT * FROM uptime_checks WHERE service_id = +CAST(sqlc.arg(service_id) AS INTEGER) ORDER BY id;

-- name: ListUptimeSchedule :many
-- Every check the scheduler probes: those of live services in live
-- projects, with where their service runs and its names for alerts and
-- events, and the organizations' outside checks, with 0 and '' for the
-- service's part. An organization's cap counts these rows too, so a check
-- that can't run never takes a place.
SELECT uptime_checks.id, CAST(coalesce(uptime_checks.service_id, 0) AS INTEGER) AS service_id,
  uptime_checks.url, uptime_checks.expect_status, uptime_checks.interval_s, uptime_checks.timeout_ms,
  uptime_checks.failures, uptime_checks.retry_s, uptime_checks.slow_ms, uptime_checks.confirm,
  CAST(coalesce(environments.server_id, 0) AS INTEGER) AS server_id,
  CAST(coalesce(environments.id, 0) AS INTEGER) AS environment_id,
  CAST(coalesce(projects.id, 0) AS INTEGER) AS project_id,
  CAST(coalesce(projects.org_id, uptime_checks.org_id) AS INTEGER) AS org_id,
  CAST(coalesce(projects.name, '') AS TEXT) AS project, CAST(coalesce(environments.name, '') AS TEXT) AS environment,
  CAST(coalesce(services.name, '') AS TEXT) AS service
FROM uptime_checks
LEFT JOIN services ON services.id = uptime_checks.service_id
LEFT JOIN environments ON environments.id = services.environment_id
LEFT JOIN projects ON projects.id = environments.project_id
WHERE services.archived_at IS NULL AND projects.archived_at IS NULL;

-- name: ListProtectedDomains :many
-- The verified, serving domains of services behind a password or a Dock
-- login, with the mode and (for a login) the sealed access key: where the
-- scheduler's probes carry a session (ADR 0030). service_access holds
-- protected services only, so it leads (CROSS JOIN keeps the order) and
-- domains are read by service.
SELECT domains.hostname, domains.service_id, service_access.mode, service_access.key
FROM service_access
CROSS JOIN domains ON domains.service_id = service_access.service_id
WHERE domains.verified_at IS NOT NULL AND domains.redirect_to = '';

-- name: ListCheckPaths :many
-- The paths of verified domains, with the service that answers each, the
-- domain's own, and whose protection a visitor meets: access_service is 0
-- where neither has any. A path is down while the domain's own service is
-- archived.
SELECT domains.hostname, domain_paths.path, domain_paths.service_id, domains.service_id AS domain_service_id,
  CAST(coalesce(own.service_id, home.service_id, 0) AS INTEGER) AS access_service,
  CAST(coalesce(own.mode, home.mode, '') AS TEXT) AS mode,
  CAST(CASE WHEN own.service_id IS NOT NULL THEN own.key ELSE home.key END AS BLOB) AS access_key,
  CAST(services.archived_at IS NOT NULL AS BOOLEAN) AS down
FROM domain_paths
JOIN domains ON domains.id = domain_paths.domain_id
JOIN services ON services.id = domains.service_id
LEFT JOIN service_access AS own ON own.service_id = domain_paths.service_id
LEFT JOIN service_access AS home ON home.service_id = domains.service_id
WHERE domains.verified_at IS NOT NULL;

-- name: AddUptimeProbe :exec
-- Adds probes (total, up of them) to their check's minute row: one, or
-- the failed ones held back until a run of failures ended.
INSERT INTO uptime_stats (check_id, res, at, up, total, latency_ms_sum) VALUES (?, 60, ?, ?, ?, ?)
ON CONFLICT (check_id, res, at) DO UPDATE SET
  up = uptime_stats.up + excluded.up, total = uptime_stats.total + excluded.total,
  latency_ms_sum = uptime_stats.latency_ms_sum + excluded.latency_ms_sum;

-- name: RollupUptimeHour :exec
-- Sums the minute rows of the hour [from_at, to_at) into one hour row per
-- check. Running it again for the same hour gives the same rows.
INSERT OR REPLACE INTO uptime_stats (check_id, res, at, up, total, latency_ms_sum)
SELECT m.check_id, 3600, sqlc.arg(from_at), sum(m.up), sum(m.total), sum(m.latency_ms_sum)
FROM uptime_stats AS m WHERE m.res = 60 AND m.at >= +sqlc.arg(from_at) AND m.at < +sqlc.arg(to_at)
GROUP BY m.check_id;

-- name: RollupUptimeDay :exec
-- Sums the hour rows of the UTC day [from_at, to_at) into one day row
-- per check, for status pages' 90-day history (ADR 0073). Running it
-- again for the same day gives the same rows.
INSERT OR REPLACE INTO uptime_stats (check_id, res, at, up, total, latency_ms_sum)
SELECT h.check_id, 86400, sqlc.arg(from_at), sum(h.up), sum(h.total), sum(h.latency_ms_sum)
FROM uptime_stats AS h WHERE h.res = 3600 AND h.at >= +sqlc.arg(from_at) AND h.at < +sqlc.arg(to_at)
GROUP BY h.check_id;

-- name: LastUptimeDay :one
-- The start of the newest day row, 0 for none: where day rollups carry
-- on after a restart.
SELECT CAST(coalesce(max(at), 0) AS INTEGER) FROM uptime_stats WHERE res = 86400;

-- name: PruneUptimeStats :exec
DELETE FROM uptime_stats WHERE res = +? AND at < +?;

-- name: UptimeTotals :many
-- A service's checks' probes over the last day (minute rows), and over
-- the last week and month: hour rows before minute_from, the first minute
-- not yet rolled into an hour, and minute rows from it. CROSS JOIN, as in
-- UptimeSeries.
SELECT s.check_id,
  CAST(coalesce(sum(CASE WHEN s.res = 60 AND s.at >= sqlc.arg(since_day) THEN s.up END), 0) AS INTEGER) AS up_day,
  CAST(coalesce(sum(CASE WHEN s.res = 60 AND s.at >= sqlc.arg(since_day) THEN s.total END), 0) AS INTEGER) AS total_day,
  CAST(coalesce(sum(CASE WHEN s.at >= sqlc.arg(since_week) AND (s.res = 3600 OR s.at >= sqlc.arg(minute_from)) THEN s.up END), 0) AS INTEGER) AS up_week,
  CAST(coalesce(sum(CASE WHEN s.at >= sqlc.arg(since_week) AND (s.res = 3600 OR s.at >= sqlc.arg(minute_from)) THEN s.total END), 0) AS INTEGER) AS total_week,
  CAST(coalesce(sum(CASE WHEN s.res = 3600 OR s.at >= sqlc.arg(minute_from) THEN s.up END), 0) AS INTEGER) AS up_month,
  CAST(coalesce(sum(CASE WHEN s.res = 3600 OR s.at >= sqlc.arg(minute_from) THEN s.total END), 0) AS INTEGER) AS total_month
FROM uptime_checks AS c
CROSS JOIN uptime_stats AS s ON s.check_id = c.id
WHERE c.service_id = +CAST(sqlc.arg(service_id) AS INTEGER)
  AND ((s.res = 3600 AND s.at >= +sqlc.arg(since_month) AND s.at < +sqlc.arg(minute_from)) OR (s.res = 60 AND s.at >= +sqlc.arg(since_day)))
GROUP BY c.id;

-- name: UptimeSeries :many
-- A service's checks' probes since since (within the last day), in
-- 30-minute buckets. CROSS JOIN reads each check's rows through
-- uptime_stats' key instead of every check's through the time index.
SELECT s.check_id, CAST(s.at / 1800 * 1800 AS INTEGER) AS bucket,
  CAST(sum(s.up) AS INTEGER) AS up, CAST(sum(s.total) AS INTEGER) AS total
FROM uptime_checks AS c
CROSS JOIN uptime_stats AS s ON s.check_id = c.id
WHERE c.service_id = +CAST(sqlc.arg(service_id) AS INTEGER) AND s.res = 60 AND s.at >= +sqlc.arg(since)
GROUP BY s.check_id, bucket;

-- name: UptimeProjectSummary :many
-- Every check of a project's services with its probes over the last day:
-- the overview's uptime per service.
SELECT c.id, CAST(c.service_id AS INTEGER) AS service_id,
  CAST(coalesce(sum(s.up), 0) AS INTEGER) AS up, CAST(coalesce(sum(s.total), 0) AS INTEGER) AS total
FROM uptime_checks AS c
JOIN services ON services.id = c.service_id
JOIN environments ON environments.id = services.environment_id
LEFT JOIN uptime_stats AS s ON s.check_id = c.id AND s.res = 60 AND s.at >= +sqlc.arg(since)
WHERE environments.project_id = +sqlc.arg(project_id)
GROUP BY c.id;

-- name: ListUptimeIncidents :many
-- The newest per_check alerts of each of a service's checks, in no
-- order (a few rows, sorted by the caller). Newer alerts of a key are
-- counted through alerts_key.
SELECT alerts.id, alerts.key, alerts.title, alerts.message, alerts.server, alerts.opened_at, alerts.resolved_at
FROM alerts
WHERE alerts.key IN (SELECT 'uptime:' || uptime_checks.id FROM uptime_checks WHERE uptime_checks.service_id = +CAST(sqlc.arg(service_id) AS INTEGER))
  AND (SELECT count(*) FROM alerts AS newer WHERE newer.key = alerts.key AND newer.id > alerts.id) < CAST(sqlc.arg(per_check) AS INTEGER);

-- name: ListOutsideUptimeChecks :many
-- An organization's outside checks (no service), oldest first.
SELECT * FROM uptime_checks WHERE org_id = +CAST(sqlc.arg(org_id) AS INTEGER) ORDER BY id;

-- name: OutsideUptimeTotals :many
-- UptimeTotals for an organization's outside checks.
SELECT s.check_id,
  CAST(coalesce(sum(CASE WHEN s.res = 60 AND s.at >= sqlc.arg(since_day) THEN s.up END), 0) AS INTEGER) AS up_day,
  CAST(coalesce(sum(CASE WHEN s.res = 60 AND s.at >= sqlc.arg(since_day) THEN s.total END), 0) AS INTEGER) AS total_day,
  CAST(coalesce(sum(CASE WHEN s.at >= sqlc.arg(since_week) AND (s.res = 3600 OR s.at >= sqlc.arg(minute_from)) THEN s.up END), 0) AS INTEGER) AS up_week,
  CAST(coalesce(sum(CASE WHEN s.at >= sqlc.arg(since_week) AND (s.res = 3600 OR s.at >= sqlc.arg(minute_from)) THEN s.total END), 0) AS INTEGER) AS total_week,
  CAST(coalesce(sum(CASE WHEN s.res = 3600 OR s.at >= sqlc.arg(minute_from) THEN s.up END), 0) AS INTEGER) AS up_month,
  CAST(coalesce(sum(CASE WHEN s.res = 3600 OR s.at >= sqlc.arg(minute_from) THEN s.total END), 0) AS INTEGER) AS total_month
FROM uptime_checks AS c
CROSS JOIN uptime_stats AS s ON s.check_id = c.id
WHERE c.org_id = +CAST(sqlc.arg(org_id) AS INTEGER)
  AND ((s.res = 3600 AND s.at >= +sqlc.arg(since_month) AND s.at < +sqlc.arg(minute_from)) OR (s.res = 60 AND s.at >= +sqlc.arg(since_day)))
GROUP BY c.id;

-- name: OutsideUptimeSeries :many
-- UptimeSeries for an organization's outside checks.
SELECT s.check_id, CAST(s.at / 1800 * 1800 AS INTEGER) AS bucket,
  CAST(sum(s.up) AS INTEGER) AS up, CAST(sum(s.total) AS INTEGER) AS total
FROM uptime_checks AS c
CROSS JOIN uptime_stats AS s ON s.check_id = c.id
WHERE c.org_id = +CAST(sqlc.arg(org_id) AS INTEGER) AND s.res = 60 AND s.at >= +sqlc.arg(since)
GROUP BY s.check_id, bucket;

-- name: ListOutsideUptimeIncidents :many
-- ListUptimeIncidents for an organization's outside checks.
SELECT alerts.id, alerts.key, alerts.title, alerts.message, alerts.server, alerts.opened_at, alerts.resolved_at
FROM alerts
WHERE alerts.key IN (SELECT 'uptime:' || uptime_checks.id FROM uptime_checks WHERE uptime_checks.org_id = +CAST(sqlc.arg(org_id) AS INTEGER))
  AND (SELECT count(*) FROM alerts AS newer WHERE newer.key = alerts.key AND newer.id > alerts.id) < CAST(sqlc.arg(per_check) AS INTEGER);

-- name: ListOutsideUptimeUses :many
-- The status page components each of an organization's outside checks
-- feeds, in no order (a few rows, sorted by the caller).
SELECT src.check_id, sp.slug AS page, sc.name AS component
FROM uptime_checks AS c
JOIN status_sources AS src ON src.check_id = c.id
JOIN status_components AS sc ON sc.id = src.component_id
JOIN status_pages AS sp ON sp.id = sc.page_id
WHERE c.org_id = +CAST(sqlc.arg(org_id) AS INTEGER);

-- name: DeleteEnvironmentUptimeChecks :exec
-- Removes a closed preview's checks; their history goes with them.
DELETE FROM uptime_checks
WHERE service_id IN (SELECT id FROM services WHERE environment_id = +?);

-- name: DeleteOrgUptimeChecks :exec
-- An organization's outside checks, when it is deleted; their statistics
-- and sources go with them.
DELETE FROM uptime_checks WHERE org_id = +CAST(sqlc.arg(org_id) AS INTEGER);

-- name: OpenUptimeDown :exec
-- A check's confirmed down from started_at, unless one is open already
-- (it was down before a restart).
INSERT INTO uptime_events (check_id, kind, started_at, error, server)
SELECT sqlc.arg(check_id), 'down', sqlc.arg(started_at), sqlc.arg(error), sqlc.arg(server)
WHERE NOT EXISTS (SELECT 1 FROM uptime_events WHERE check_id = +sqlc.arg(check_id) AND kind = 'down' AND ended_at IS NULL);

-- name: EndUptimeDowns :exec
-- Ends a check's open down: it answered again. Never one that started
-- after ended_at.
UPDATE uptime_events SET ended_at = sqlc.arg(ended_at)
WHERE check_id = +sqlc.arg(check_id) AND kind = 'down' AND ended_at IS NULL AND started_at <= +sqlc.arg(ended_at);

-- name: AddUptimeEvent :one
-- A blip or probe problem that ended at ended_at.
INSERT INTO uptime_events (check_id, kind, started_at, ended_at, count, error, server, other)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: ExtendUptimeEvent :exec
-- Another blip or probe problem soon after the last: counted into its row.
UPDATE uptime_events SET ended_at = ?, count = count + 1, error = ?, server = ?, other = ? WHERE id = +?;

-- name: PruneUptimeEvents :exec
-- Downs ended before downs_before, blips and probe problems before
-- others_before.
DELETE FROM uptime_events WHERE ended_at < +sqlc.arg(downs_before)
  OR (ended_at < +sqlc.arg(others_before) AND kind != 'down');

-- name: ListUptimeEvents :many
-- The newest per_check events (downs, blips, probe problems) of each of
-- a service's checks, in no order (sorted by the caller): those with no
-- per_check-th newer one, looked for through uptime_events_check, which
-- reads at most per_check rows each.
SELECT ev.* FROM uptime_checks AS c
CROSS JOIN uptime_events AS ev ON ev.check_id = c.id AND ev.kind IN ('down', 'blip', 'probe_problem')
WHERE c.service_id = +CAST(sqlc.arg(service_id) AS INTEGER)
  AND (SELECT 1 FROM uptime_events AS newer WHERE newer.check_id = ev.check_id
    AND newer.kind IN ('down', 'blip', 'probe_problem') AND newer.started_at > ev.started_at
    LIMIT 1 OFFSET CAST(sqlc.arg(per_check) AS INTEGER) - 1) IS NULL;

-- name: ListOutsideUptimeEvents :many
-- ListUptimeEvents for an organization's outside checks.
SELECT ev.* FROM uptime_checks AS c
CROSS JOIN uptime_events AS ev ON ev.check_id = c.id AND ev.kind IN ('down', 'blip', 'probe_problem')
WHERE c.org_id = +CAST(sqlc.arg(org_id) AS INTEGER)
  AND (SELECT 1 FROM uptime_events AS newer WHERE newer.check_id = ev.check_id
    AND newer.kind IN ('down', 'blip', 'probe_problem') AND newer.started_at > ev.started_at
    LIMIT 1 OFFSET CAST(sqlc.arg(per_check) AS INTEGER) - 1) IS NULL;
