-- name: OpenAlert :one
INSERT INTO alerts (key, kind, severity, title, message, project, environment, service, server, opened_at, updated_at, project_id, service_id, command, target, org_id, muted_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UnmuteAlert :exec
-- An alert held by a maintenance window, sent once the window ended.
UPDATE alerts SET muted_by = NULL WHERE id = +?;

-- name: UpdateAlert :exec
-- The condition holds (again): what the alert says now and how many
-- times it occurred; it is no longer cleared (ADR 0097).
UPDATE alerts SET severity = ?, title = ?, message = ?, project = ?, server = ?, command = ?, target = ?, count = ?, cleared_at = NULL, updated_at = ? WHERE id = +?;

-- name: ClearAlert :exec
-- The condition of an alert that settles before it resolves cleared at
-- `at` (ADR 0097); the statistics tick resolves it once it stayed clear.
UPDATE alerts SET cleared_at = sqlc.arg(at) WHERE id = +sqlc.arg(id) AND resolved_at IS NULL;

-- name: ResolveAlert :exec
UPDATE alerts SET resolved_at = sqlc.arg(at), updated_at = sqlc.arg(at) WHERE id = +sqlc.arg(id) AND resolved_at IS NULL;

-- name: GetAlert :one
SELECT * FROM alerts WHERE id = +?;

-- name: ListOpenAlerts :many
-- Read once when the daemon starts; the alert engine keeps them in memory.
SELECT * FROM alerts WHERE resolved_at IS NULL ORDER BY id DESC;

-- name: ListAlerts :many
-- An org's alerts (org 0: the platform's), open or not, newest first;
-- page with before_id.
SELECT * FROM alerts
WHERE coalesce(org_id, 0) = +CAST(sqlc.arg(org) AS INTEGER) AND id < +sqlc.arg(before_id)
ORDER BY id DESC LIMIT +sqlc.arg(max_rows);

-- name: ListResolvedAlerts :many
-- An org's alerts (org 0: the platform's) resolved at or after
-- resolved_since, newest first; page with before_id.
SELECT * FROM alerts
WHERE resolved_at >= sqlc.arg(resolved_since) AND coalesce(org_id, 0) = +CAST(sqlc.arg(org) AS INTEGER) AND id < +sqlc.arg(before_id)
ORDER BY id DESC LIMIT +sqlc.arg(max_rows);

-- name: ListResolvedOutgoingAlerts :many
-- Alerts about services' outgoing requests resolved at or after
-- resolved_since, oldest first; one resolved by hand never cleared.
SELECT * FROM alerts
WHERE resolved_at >= sqlc.arg(resolved_since) AND kind IN ('outgoing_refused', 'outgoing_jump') AND service_id IS NOT NULL
ORDER BY resolved_at;

-- name: AlertProjectOrg :one
-- The org of the project an alert is about.
SELECT org_id FROM projects WHERE id = +?;

-- name: AlertServiceOrg :one
-- The org of the service an alert is about.
SELECT projects.org_id FROM services
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
WHERE services.id = +?;

-- name: PruneResolvedAlerts :execrows
DELETE FROM alerts WHERE resolved_at < +?;

-- name: CreateAlertChannel :one
INSERT INTO alert_channels (org_id, name, kind, target, config, min_severity, renotify_minutes, errors, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: SetAlertChannelErrors :one
UPDATE alert_channels SET errors = ? WHERE id = +?
RETURNING *;

-- name: ListAlertChannels :many
-- An org's channels (org 0: the platform's), by name.
SELECT * FROM alert_channels WHERE coalesce(org_id, 0) = +CAST(sqlc.arg(org) AS INTEGER) ORDER BY name;

-- name: GetAlertChannel :one
SELECT * FROM alert_channels WHERE coalesce(org_id, 0) = +CAST(sqlc.arg(org) AS INTEGER) AND name = +sqlc.arg(name);

-- name: GetAlertChannelByID :one
SELECT * FROM alert_channels WHERE id = +?;

-- name: DeleteAlertChannel :exec
DELETE FROM alert_channels WHERE id = +?;

-- name: SetAlertChannelSent :exec
UPDATE alert_channels SET last_sent_at = ?, failures = 0 WHERE id = +?;

-- name: SetAlertChannelFailed :exec
UPDATE alert_channels SET last_error = ?, last_error_at = ?, failures = failures + 1 WHERE id = +?;

-- name: AddAlertNotice :exec
INSERT OR REPLACE INTO alert_notices (alert_id, channel_id, notified_at) VALUES (?, ?, ?);

-- name: ListNoticedChannels :many
-- The channels told about an alert, whichever org they are in now.
SELECT alert_channels.* FROM alert_notices
JOIN alert_channels ON alert_channels.id = alert_notices.channel_id
WHERE alert_notices.alert_id = +?;

-- name: DeleteAlertNotices :exec
DELETE FROM alert_notices WHERE alert_id = +?;

-- name: ListDueReminders :many
-- Open alerts a channel was told about longer than its renotify interval
-- ago. Notices exist only for open alerts, a handful at a time.
SELECT alert_notices.alert_id, sqlc.embed(alert_channels) FROM alert_notices
JOIN alert_channels ON alert_channels.id = alert_notices.channel_id
WHERE alert_channels.renotify_minutes > 0
  AND alert_notices.notified_at + alert_channels.renotify_minutes * 60 <= CAST(sqlc.arg(now) AS INTEGER);

-- name: ListFailedLatestReleases :many
-- Services whose newest release failed: what failed-deploy alerts should
-- be open after the alert engine missed events, with their cause. One pass over services
-- (CROSS JOIN keeps SQLite from scanning releases instead), each newest
-- release found through (service_id, number), walking back past canceled
-- ones: a cancel is no outcome (ADR 0086).
SELECT projects.id AS project_id, services.id AS service_id,
  projects.name AS project, environments.name AS environment, services.name AS service,
  releases.number, releases.error,
  -- Its diagnosis's cause, when a rule matched (ADR 0071).
  CAST(coalesce((SELECT d.summary FROM diagnoses d WHERE d.release_id = releases.id AND d.rule <> '' ORDER BY d.id DESC LIMIT 1), '') AS TEXT) AS cause,
  -- Whether an earlier release still serves (releases_one_active).
  CAST(EXISTS (SELECT 1 FROM releases active WHERE active.service_id = services.id AND active.status = 'active') AS BOOLEAN) AS serving
FROM services
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
CROSS JOIN releases ON releases.service_id = services.id
  AND releases.number = (SELECT newest.number FROM releases newest WHERE newest.service_id = services.id
    AND newest.error_code <> 'deploy_canceled' ORDER BY newest.number DESC LIMIT 1)
WHERE releases.status = 'failed' AND services.archived_at IS NULL;

-- Rename only open alerts of this project; closed alerts keep their snapshots.
-- name: RenameProjectAlerts :many
UPDATE alerts SET project = sqlc.arg(name),
    title = replace(title, sqlc.arg(old_name) || '/' || environment || '/' || service, sqlc.arg(name) || '/' || environment || '/' || service),
    command = replace(command, '-p ' || sqlc.arg(old_name) || ' ', '-p ' || sqlc.arg(name) || ' ')
WHERE project_id = +sqlc.arg(project_id) AND resolved_at IS NULL
RETURNING *;

-- An environment's alerts are read by its name (a token limited to it), so
-- closed ones follow a rename too. No index: renames are rare.
-- name: RenameEnvironmentAlerts :many
UPDATE alerts SET environment = sqlc.arg(name),
    title = replace(title, project || '/' || sqlc.arg(old_name) || '/' || service, project || '/' || sqlc.arg(name) || '/' || service),
    command = replace(command, '-e ' || sqlc.arg(old_name) || ' ', '-e ' || sqlc.arg(name) || ' ')
WHERE project_id = +sqlc.arg(project_id) AND environment = sqlc.arg(old_name)
RETURNING *;

-- name: RenameServiceAlerts :many
UPDATE alerts SET service = sqlc.arg(name),
    title = replace(title, project || '/' || environment || '/' || sqlc.arg(old_name), project || '/' || environment || '/' || sqlc.arg(name)),
    command = rtrim(replace(command || ' ', '-s ' || sqlc.arg(old_name) || ' ', '-s ' || sqlc.arg(name) || ' '))
WHERE service_id = +sqlc.arg(service_id) AND service = sqlc.arg(old_name)
RETURNING *;

-- name: ListAlertChannelCopies :many
-- Platform channels still to be copied into an org (0070_org_alerts.sql).
SELECT sqlc.embed(alert_channels), alert_channel_copies.org_id AS copy_org_id FROM alert_channel_copies
JOIN alert_channels ON alert_channels.id = alert_channel_copies.channel_id;

-- name: DeleteAlertChannelCopy :exec
DELETE FROM alert_channel_copies WHERE channel_id = +? AND org_id = +?;

-- ListEmailChannels is every email channel, the platform's and every
-- org's, to move their settings onto the platform's SMTP server.
-- name: ListEmailChannels :many
SELECT * FROM alert_channels WHERE kind = 'email' ORDER BY id;

-- name: SetAlertChannelConfig :exec
UPDATE alert_channels SET config = ?, target = ? WHERE id = +?;

-- name: GetHeartbeat :one
-- The outside heartbeat (ADR 0097); no row while none is set. Read on
-- start and after a change, then kept in memory.
SELECT * FROM heartbeat WHERE id = 1;

-- name: SetHeartbeat :exec
INSERT INTO heartbeat (id, url, target, minutes, updated_by, updated_at) VALUES (1, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET url = excluded.url, target = excluded.target, minutes = excluded.minutes,
    updated_by = excluded.updated_by, updated_at = excluded.updated_at;

-- name: DeleteHeartbeat :exec
DELETE FROM heartbeat WHERE id = 1;
