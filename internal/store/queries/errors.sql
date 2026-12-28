-- Error issues (ADR 0062, "One place for errors"). The statistics tick
-- writes them in one transaction a minute; the errors page reads them in
-- a fixed number of queries: the issues, their counts for trends, and the
-- facets.

-- name: GetErrorIssueByFingerprint :one
SELECT * FROM error_issues WHERE service_id = +? AND fingerprint = +?;

-- name: CreateErrorIssue :one
INSERT INTO error_issues (org_id, project_id, environment_id, service_id, fingerprint, source, title, culprit, sample,
                          count, first_seen, last_seen, first_release, last_release)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateErrorIssueSeen :exec
-- An issue seen again: the tick has read it in the same transaction and
-- passes what it becomes (a resolved one reopens as regressed, an
-- ignored one stays resolved).
UPDATE error_issues SET count = ?, title = ?, culprit = ?, sample = ?, last_seen = ?, last_release = ?,
                        resolved_at = ?, resolved_by = ?, regressed_at = ?
WHERE id = +?;

-- name: CountServiceErrorIssues :one
-- A service's issues, against the cap on how many it may have.
SELECT count(*) FROM error_issues WHERE service_id = +?;

-- name: AddErrorCount :exec
INSERT INTO error_counts (issue_id, hour, count) VALUES (?, ?, ?)
ON CONFLICT (issue_id, hour) DO UPDATE SET count = count + excluded.count;

-- name: ListBusyErrorIssues :many
-- Which of some issues (a JSON array of IDs) had at least min_count
-- errors in an hour since from_hour, with their busiest such hour: the
-- ones that may spike.
SELECT issue_id, CAST(max(count) AS INTEGER) AS count FROM error_counts
WHERE hour >= +sqlc.arg(from_hour) AND count >= +sqlc.arg(min_count)
  AND issue_id IN (SELECT value FROM json_each(CAST(sqlc.arg(ids) AS TEXT)))
GROUP BY issue_id;

-- name: GetErrorTarget :one
-- Where a service's errors go: its environment, project and org (with
-- their names, for alerts), the server it runs on, its active release's
-- number (0 for none) and whether it, its environment or its project is
-- archived.
SELECT services.id, services.environment_id, environments.project_id, projects.org_id, environments.server_id,
       projects.name AS project, environments.name AS environment, services.name AS service,
       CAST(services.archived_at IS NOT NULL OR environments.archived_at IS NOT NULL OR projects.archived_at IS NOT NULL AS INTEGER) AS archived,
       CAST(coalesce((SELECT number FROM releases WHERE releases.service_id = services.id AND releases.status = 'active'), 0) AS INTEGER) AS active_release
FROM services
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
WHERE services.id = +?;

-- name: ListOrgErrorIssues :many
-- An org's issues in live services, last seen first, without samples.
-- environment '' is every environment; state 0 every issue, 1 open ones,
-- 2 resolved ones.
SELECT i.id, i.fingerprint, i.source, i.title, i.culprit, i.count, i.first_seen, i.last_seen, i.first_release,
       i.last_release, i.resolved_at, i.resolved_by, i.regressed_at, i.ignored_at, i.ignored_by,
       i.ignored_until, i.ignored_until_count, i.ignored_until_spike, i.project_id, i.environment_id, i.service_id,
       p.name AS project, e.name AS environment, s.name AS service
FROM error_issues i
JOIN services s ON s.id = i.service_id
JOIN environments e ON e.id = i.environment_id
JOIN projects p ON p.id = i.project_id
WHERE i.org_id = +sqlc.arg(org_id)
  AND (CAST(sqlc.arg(environment) AS TEXT) = '' OR e.name = CAST(sqlc.arg(environment) AS TEXT))
  AND (CAST(sqlc.arg(state) AS INTEGER) = 0 OR (i.resolved_at IS NULL) = (CAST(sqlc.arg(state) AS INTEGER) = 1))
  AND s.archived_at IS NULL AND e.archived_at IS NULL AND p.archived_at IS NULL
  AND i.environment_id NOT IN (SELECT value FROM json_each(CAST(sqlc.arg(hidden_environments) AS TEXT)))
ORDER BY i.last_seen DESC
LIMIT +sqlc.arg(max_rows);

-- name: ListOrgOpenErrorIssues :many
-- ListOrgErrorIssues for the open ones, through their own index: an org
-- may have few among many resolved ones.
SELECT i.id, i.fingerprint, i.source, i.title, i.culprit, i.count, i.first_seen, i.last_seen, i.first_release,
       i.last_release, i.resolved_at, i.resolved_by, i.regressed_at, i.ignored_at, i.ignored_by,
       i.ignored_until, i.ignored_until_count, i.ignored_until_spike, i.project_id, i.environment_id, i.service_id,
       p.name AS project, e.name AS environment, s.name AS service
FROM error_issues i
JOIN services s ON s.id = i.service_id
JOIN environments e ON e.id = i.environment_id
JOIN projects p ON p.id = i.project_id
WHERE i.org_id = +sqlc.arg(org_id) AND i.resolved_at IS NULL
  AND (CAST(sqlc.arg(environment) AS TEXT) = '' OR e.name = CAST(sqlc.arg(environment) AS TEXT))
  AND s.archived_at IS NULL AND e.archived_at IS NULL AND p.archived_at IS NULL
  AND i.environment_id NOT IN (SELECT value FROM json_each(CAST(sqlc.arg(hidden_environments) AS TEXT)))
ORDER BY i.last_seen DESC
LIMIT +sqlc.arg(max_rows);

-- name: ListProjectErrorIssues :many
-- ListOrgErrorIssues for one project.
SELECT i.id, i.fingerprint, i.source, i.title, i.culprit, i.count, i.first_seen, i.last_seen, i.first_release,
       i.last_release, i.resolved_at, i.resolved_by, i.regressed_at, i.ignored_at, i.ignored_by,
       i.ignored_until, i.ignored_until_count, i.ignored_until_spike, i.project_id, i.environment_id, i.service_id,
       p.name AS project, e.name AS environment, s.name AS service
FROM error_issues i
JOIN services s ON s.id = i.service_id
JOIN environments e ON e.id = i.environment_id
JOIN projects p ON p.id = i.project_id
WHERE i.project_id = +sqlc.arg(project_id)
  AND (CAST(sqlc.arg(environment) AS TEXT) = '' OR e.name = CAST(sqlc.arg(environment) AS TEXT))
  AND (CAST(sqlc.arg(state) AS INTEGER) = 0 OR (i.resolved_at IS NULL) = (CAST(sqlc.arg(state) AS INTEGER) = 1))
  AND s.archived_at IS NULL AND e.archived_at IS NULL AND p.archived_at IS NULL
  AND i.environment_id NOT IN (SELECT value FROM json_each(CAST(sqlc.arg(hidden_environments) AS TEXT)))
ORDER BY i.last_seen DESC
LIMIT +sqlc.arg(max_rows);

-- name: ListServiceErrorIssues :many
-- ListOrgErrorIssues for one service.
SELECT i.id, i.fingerprint, i.source, i.title, i.culprit, i.count, i.first_seen, i.last_seen, i.first_release,
       i.last_release, i.resolved_at, i.resolved_by, i.regressed_at, i.ignored_at, i.ignored_by,
       i.ignored_until, i.ignored_until_count, i.ignored_until_spike, i.project_id, i.environment_id, i.service_id,
       p.name AS project, e.name AS environment, s.name AS service
FROM error_issues i
JOIN services s ON s.id = i.service_id
JOIN environments e ON e.id = i.environment_id
JOIN projects p ON p.id = i.project_id
WHERE i.service_id = +sqlc.arg(service_id)
  AND (CAST(sqlc.arg(state) AS INTEGER) = 0 OR (i.resolved_at IS NULL) = (CAST(sqlc.arg(state) AS INTEGER) = 1))
  AND s.archived_at IS NULL AND e.archived_at IS NULL AND p.archived_at IS NULL
ORDER BY i.last_seen DESC
LIMIT +sqlc.arg(max_rows);

-- name: ListErrorCounts :many
-- The hourly counts since an hour of some issues (a JSON array of IDs):
-- the trends a list shows.
SELECT issue_id, hour, count FROM error_counts
WHERE hour >= +sqlc.arg(since_hour) AND issue_id IN (SELECT value FROM json_each(CAST(sqlc.arg(ids) AS TEXT)));

-- name: ListErrorFacets :many
-- An org's open issues per live service: how many, how many are new or
-- regressed (first seen since new_since), and their errors since
-- since_hour. environment '' is every environment.
SELECT i.service_id, i.project_id, i.environment_id, p.name AS project, e.name AS environment, s.name AS service,
       count(*) AS issues,
       CAST(sum(i.regressed_at IS NOT NULL OR i.first_seen > sqlc.arg(new_since)) AS INTEGER) AS new_issues,
       CAST(sum((SELECT coalesce(sum(c.count), 0) FROM error_counts c
                 WHERE c.issue_id = i.id AND c.hour >= +sqlc.arg(since_hour))) AS INTEGER) AS events
FROM error_issues i
JOIN services s ON s.id = i.service_id
JOIN environments e ON e.id = i.environment_id
JOIN projects p ON p.id = i.project_id
WHERE i.org_id = +sqlc.arg(org_id) AND i.resolved_at IS NULL
  AND (CAST(sqlc.arg(environment) AS TEXT) = '' OR e.name = CAST(sqlc.arg(environment) AS TEXT))
  AND s.archived_at IS NULL AND e.archived_at IS NULL AND p.archived_at IS NULL
GROUP BY i.service_id;

-- name: GetErrorIssue :one
-- One issue with its sample and where it is.
SELECT sqlc.embed(error_issues), p.name AS project, e.name AS environment, s.name AS service,
       CAST(s.archived_at IS NOT NULL OR e.archived_at IS NOT NULL OR p.archived_at IS NOT NULL AS INTEGER) AS archived
FROM error_issues
JOIN services s ON s.id = error_issues.service_id
JOIN environments e ON e.id = error_issues.environment_id
JOIN projects p ON p.id = error_issues.project_id
WHERE error_issues.id = +?;

-- name: SumErrorCounts :many
-- Some issues' errors from from_hour up to before_hour: the week spike
-- detection compares an issue's last hours with.
SELECT issue_id, CAST(sum(count) AS INTEGER) AS count
FROM error_counts
WHERE hour >= +sqlc.arg(from_hour) AND hour < +sqlc.arg(before_hour) AND issue_id IN (sqlc.slice(ids))
GROUP BY issue_id;

-- name: ListErrorIssueCounts :many
-- One issue's hourly counts since an hour, oldest first.
SELECT hour, count FROM error_counts WHERE issue_id = +? AND hour >= +? ORDER BY hour;

-- name: ResolveErrorIssue :execrows
-- It keeps when it regressed, for UndoErrorIssue.
UPDATE error_issues SET resolved_at = ?, resolved_by = ?
WHERE id = +? AND resolved_at IS NULL;

-- name: IgnoreErrorIssue :execrows
-- Ignoring resolves the issue too, so every open list leaves it out.
-- Ignoring an ignored issue changes how long. It keeps when it regressed,
-- for UndoErrorIssue.
UPDATE error_issues SET ignored_at = sqlc.arg(at), ignored_by = sqlc.arg(by),
                        ignored_until = sqlc.arg(until), ignored_until_count = sqlc.arg(until_count),
                        ignored_until_spike = sqlc.arg(until_spike),
                        resolved_by = CASE WHEN resolved_at IS NULL OR resolved_by = '' THEN sqlc.arg(by) ELSE resolved_by END,
                        resolved_at = coalesce(resolved_at, sqlc.arg(at))
WHERE id = +sqlc.arg(id) AND (ignored_at IS NULL OR ignored_until IS NOT sqlc.arg(until)
                              OR ignored_until_count != sqlc.arg(until_count) OR ignored_until_spike != sqlc.arg(until_spike));

-- name: UnignoreErrorIssue :execrows
-- It stays resolved: seen again, it regresses.
UPDATE error_issues SET ignored_at = NULL, ignored_by = '', ignored_until = NULL, ignored_until_count = 0, ignored_until_spike = 0
WHERE id = +? AND ignored_at IS NOT NULL;

-- name: ReopenErrorIssue :exec
-- An ignored issue whose time, count or spike came: open again.
UPDATE error_issues SET ignored_at = NULL, ignored_by = '', ignored_until = NULL, ignored_until_count = 0, ignored_until_spike = 0,
                        resolved_at = NULL, resolved_by = '', regressed_at = NULL
WHERE id = +?;

-- name: UndoErrorIssue :execrows
-- A person takes back a resolve or an ignore: open again, as it was.
UPDATE error_issues SET ignored_at = NULL, ignored_by = '', ignored_until = NULL, ignored_until_count = 0, ignored_until_spike = 0,
                        resolved_at = NULL, resolved_by = ''
WHERE id = +? AND resolved_at IS NOT NULL;

-- name: AutoResolveErrorIssues :execrows
-- Open issues without an occurrence since cutoff resolve by themselves.
UPDATE error_issues SET resolved_at = sqlc.arg(now), resolved_by = '', regressed_at = NULL
WHERE resolved_at IS NULL AND last_seen < +sqlc.arg(cutoff);

-- name: PruneErrorIssues :execrows
-- Resolved issues not seen since cutoff go, with their counts; ignored
-- ones stay, so the error stays ignored when it comes back, unless they
-- were ignored until a time that passed.
DELETE FROM error_issues WHERE resolved_at IS NOT NULL AND last_seen < +sqlc.arg(cutoff)
  AND (ignored_at IS NULL OR ignored_until < sqlc.arg(now));

-- name: PruneErrorCounts :execrows
DELETE FROM error_counts WHERE hour < +?;

-- name: CountReleaseNewErrors :one
-- The issues first seen in a release of a service, without those Dock
-- itself ignores (errorissues' byDock).
SELECT count(*) FROM error_issues WHERE service_id = +? AND first_release = +? AND ignored_by != 'Dock';

-- name: ListFollowContainers :many
-- The active release of each service on a server that has a container,
-- with what its lines are labelled with (as ListDrainContainers): what
-- the log followers (errors and drains) follow when the daemon starts
-- or the server reconnects.
SELECT sqlc.embed(releases), services.name AS service, environments.id AS environment_id,
       environments.name AS environment, environments.server_id, projects.name AS project
FROM environments
JOIN services ON services.environment_id = environments.id
JOIN releases ON releases.service_id = services.id AND releases.status = 'active'
JOIN projects ON projects.id = environments.project_id
WHERE environments.server_id = +? AND releases.container_id != '';

-- name: GetErrorSeen :one
SELECT seen_at, spiking, last_issue FROM error_seen WHERE user_id = +? AND org_id = +?;

-- name: SetErrorSeen :exec
INSERT INTO error_seen (user_id, org_id, seen_at, spiking, last_issue)
VALUES (?, ?, ?, ?, (SELECT coalesce(max(id), 0) FROM error_issues))
ON CONFLICT (user_id, org_id) DO UPDATE SET seen_at = excluded.seen_at, spiking = excluded.spiking, last_issue = excluded.last_issue;

-- name: ListOrgReleasesLive :many
-- The releases of an org's live services that went live since a time,
-- newest first: what the Errors page shows its changes next to. An empty
-- project, environment or service is every one.
SELECT r.number, r.source, r.finished_at, e.project_id, s.environment_id,
       p.name AS project, e.name AS environment, s.name AS service
FROM releases r
JOIN services s ON s.id = r.service_id
JOIN environments e ON e.id = s.environment_id
JOIN projects p ON p.id = e.project_id
WHERE p.org_id = +sqlc.arg(org_id) AND r.finished_at >= sqlc.arg(since) AND r.status IN ('active', 'superseded')
  AND (CAST(sqlc.arg(project) AS TEXT) = '' OR p.name = CAST(sqlc.arg(project) AS TEXT))
  AND (CAST(sqlc.arg(environment) AS TEXT) = '' OR e.name = CAST(sqlc.arg(environment) AS TEXT))
  AND (CAST(sqlc.arg(service) AS TEXT) = '' OR s.name = CAST(sqlc.arg(service) AS TEXT))
  AND s.archived_at IS NULL AND e.archived_at IS NULL AND p.archived_at IS NULL
ORDER BY r.finished_at DESC
LIMIT +sqlc.arg(max_rows);

-- name: ListServiceReleasesLive :many
-- ListOrgReleasesLive for one service.
SELECT number, source, finished_at FROM releases
WHERE service_id = +sqlc.arg(service_id) AND finished_at >= sqlc.arg(since) AND status IN ('active', 'superseded')
ORDER BY finished_at DESC
LIMIT +sqlc.arg(max_rows);
