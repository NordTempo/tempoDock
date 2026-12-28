-- name: CreateEnvironmentMove :one
INSERT INTO environment_moves (environment_id, from_server_id, to_server_id, max_hold_s, drain_id, created_by, started_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: AddEnvironmentMoveService :exec
INSERT INTO environment_move_services (move_id, service_id, release_id, stateful, host_port) VALUES (?, ?, ?, ?, ?);

-- name: GetEnvironmentMove :one
SELECT * FROM environment_moves WHERE id = +?;

-- name: GetLatestEnvironmentMove :one
SELECT * FROM environment_moves WHERE environment_id = +? AND to_environment_id IS NULL ORDER BY id DESC LIMIT 1;

-- name: CreateServiceMove :one
-- A move of some of an environment's services to another one.
INSERT INTO environment_moves (environment_id, to_environment_id, from_server_id, to_server_id, created_by, started_at)
VALUES (sqlc.arg(environment_id), sqlc.arg(to_environment_id), sqlc.arg(server_id), sqlc.arg(server_id), sqlc.arg(created_by), sqlc.arg(started_at))
RETURNING *;

-- name: AddServiceMoveService :exec
INSERT INTO environment_move_services (move_id, service_id, release_id, stateful, host_port, name, new_name, new_release_id, beside)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetLatestServiceMove :one
-- The latest move of services out of an environment or into it.
SELECT * FROM environment_moves
WHERE to_environment_id IS NOT NULL AND (environment_id = +sqlc.arg(environment_id) OR to_environment_id = +sqlc.arg(environment_id))
ORDER BY id DESC LIMIT 1;

-- name: ListCurrentMoves :many
-- The moves that run, and those of services that ended after a time, the
-- latest last.
SELECT * FROM environment_moves
WHERE finished_at IS NULL OR to_environment_id IS NOT NULL AND finished_at > sqlc.arg(since)
ORDER BY id;

-- name: SetServiceEnvironment :exec
UPDATE services SET environment_id = ?, name = ? WHERE id = +?;

-- name: MoveVariable :exec
-- Hands a service's variable to the environment it moves to, sealed for it.
UPDATE variables SET environment_id = ?, value = ?, pending_value = ? WHERE id = +?;

-- name: MoveServiceErrorIssues :exec
UPDATE error_issues SET project_id = ?, environment_id = ? WHERE service_id = +?;

-- name: MoveServiceVulnIgnores :exec
UPDATE vuln_ignores SET project_id = sqlc.arg(to_project_id)
WHERE org_id = +sqlc.arg(org_id) AND project_id = +sqlc.arg(project_id) AND service_id = +sqlc.arg(service_id);

-- name: MoveServiceSites :exec
UPDATE sites SET environment_id = ? WHERE service_id = +?;

-- name: MoveServiceAlerts :many
UPDATE alerts SET project_id = sqlc.arg(project_id), project = sqlc.arg(project), environment = sqlc.arg(environment), service = sqlc.arg(name),
    title = replace(title, project || '/' || environment || '/' || service, sqlc.arg(project) || '/' || sqlc.arg(environment) || '/' || sqlc.arg(name)),
    command = rtrim(replace(replace(replace(command || ' ', '-p ' || project || ' ', '-p ' || sqlc.arg(project) || ' '),
        '-e ' || environment || ' ', '-e ' || sqlc.arg(environment) || ' '), '-s ' || service || ' ', '-s ' || sqlc.arg(name) || ' '))
WHERE service_id = +sqlc.arg(service_id) AND service != ''
RETURNING *;

-- name: GetOpenEnvironmentMove :one
-- The move of an environment that hasn't finished, if any, one of services
-- out of it or into it too.
SELECT * FROM environment_moves
WHERE (environment_id = +sqlc.arg(environment_id) OR to_environment_id = +sqlc.arg(environment_id)) AND status IN ('running', 'rolling_back');

-- name: ListOpenEnvironmentMoves :many
SELECT * FROM environment_moves WHERE status IN ('running', 'rolling_back') ORDER BY id;

-- name: ListEnvironmentMoveServices :many
SELECT * FROM environment_move_services WHERE move_id = +? ORDER BY stateful DESC, service_id;

-- name: SetEnvironmentMoveStep :exec
UPDATE environment_moves SET step = ? WHERE id = +?;

-- name: SetEnvironmentMoveStatus :exec
UPDATE environment_moves SET status = ?, error = ? WHERE id = +?;

-- name: SetEnvironmentMoveDowntime :exec
UPDATE environment_moves SET downtime_from = coalesce(downtime_from, ?), downtime_to = ? WHERE id = +?;

-- name: FinishEnvironmentMove :exec
UPDATE environment_moves SET status = ?, step = ?, error = ?, notes = ?, finished_at = ? WHERE id = +?;

-- name: SetEnvironmentMoveService :exec
UPDATE environment_move_services SET status = ?, container_id = ?, copied_bytes = ?, error = ? WHERE move_id = +? AND service_id = +?;

-- name: SetEnvironmentMovePass :exec
-- Records a service's live pass: how many so far, how long the last one
-- took and what it copied in all.
UPDATE environment_move_services SET status = 'syncing', passes = ?, last_pass_ms = ?, copied_bytes = ?
WHERE move_id = +? AND service_id = +?;

-- name: SetEnvironmentServer :exec
UPDATE environments SET server_id = ? WHERE id = +?;

-- name: MoveReleaseServing :exec
-- Points an active release at its container and host port on the server
-- its environment moved to.
UPDATE releases SET host_port = ?, container_id = ? WHERE id = +?;

-- name: RetargetCloudflareRecords :many
-- Points Dock's Cloudflare records of an environment's domains at the
-- server it moved to, to be routed again; returns the hostnames.
UPDATE cloudflare_records SET server_id = +sqlc.arg(server_id), status = 'pending', attempts = 0, retry_at = NULL,
    gen = gen + 1, updated_at = sqlc.arg(updated_at)
WHERE want = 'present' AND domain_id IN (
    SELECT domains.id FROM domains JOIN services ON services.id = domains.service_id
    WHERE services.environment_id = +sqlc.arg(environment_id)
)
RETURNING hostname;

-- name: CountEnvironmentCloudflareRecords :one
-- How many of an environment's domains Dock routes through Cloudflare.
SELECT count(*) FROM cloudflare_records
JOIN domains ON domains.id = cloudflare_records.domain_id
JOIN services ON services.id = domains.service_id
WHERE services.environment_id = +? AND cloudflare_records.want = 'present';

-- name: CountEnvironmentSnapshotsOn :one
-- How many volume snapshots of an environment's services are on a server.
SELECT count(*) FROM volume_snapshots
JOIN services ON services.id = volume_snapshots.service_id
WHERE services.environment_id = +sqlc.arg(environment_id) AND volume_snapshots.server_id = +sqlc.arg(server_id);

-- name: ListEnvironmentSnapshotsOn :many
-- An environment's finished volume snapshots on a server, which a move
-- copies to its target.
SELECT volume_snapshots.* FROM volume_snapshots
JOIN services ON services.id = volume_snapshots.service_id
WHERE services.environment_id = +sqlc.arg(environment_id) AND volume_snapshots.server_id = +sqlc.arg(server_id)
  AND volume_snapshots.status = 'ready'
ORDER BY volume_snapshots.id;

-- name: MoveSnapshots :exec
-- Points an environment's snapshots with these IDs, on one server, at
-- the server that has their files.
UPDATE volume_snapshots SET server_id = +sqlc.arg(to_server_id)
WHERE server_id = +sqlc.arg(from_server_id) AND service_id IN (
    SELECT id FROM services WHERE environment_id = +sqlc.arg(environment_id)
) AND volume_snapshots.id IN (sqlc.slice(ids));

-- name: ListWhoOnlySees :many
-- The people, groups and tokens with access to an environment through a
-- grant or a limit on it or its project, and nothing that gives them the
-- other one, which is of the same kind.
SELECT CAST(coalesce(groups.name, users.email, tokens.name) AS TEXT) AS who, CAST(grants.token_id IS NOT NULL AS BOOLEAN) AS token
FROM grants LEFT JOIN groups ON groups.id = grants.group_id LEFT JOIN users ON users.id = grants.user_id LEFT JOIN tokens ON tokens.id = grants.token_id
WHERE grants.project_id = +sqlc.arg(project_id) AND (grants.environment_id IS NULL OR grants.environment_id = +sqlc.arg(environment_id))
  AND grants.kinds & +sqlc.arg(kind) != 0 AND (grants.expires_at IS NULL OR grants.expires_at > +sqlc.arg(now_unix))
  AND tokens.revoked_at IS NULL AND NOT EXISTS (
    SELECT 1 FROM grants AS more
    WHERE more.org_id = grants.org_id AND more.kinds & +sqlc.arg(kind) != 0
      AND (more.expires_at IS NULL OR more.expires_at > +sqlc.arg(now_unix))
      AND (more.group_id IS grants.group_id AND more.user_id IS grants.user_id AND more.token_id IS grants.token_id
        OR more.group_id IN (SELECT group_members.group_id FROM group_members WHERE group_members.user_id = grants.user_id)
        OR more.group_id IN (SELECT group_agents.group_id FROM group_agents WHERE group_agents.token_id = grants.token_id))
      AND (more.project_id IS NULL OR more.project_id = +sqlc.arg(to_project_id) AND (more.environment_id IS NULL OR more.environment_id = +sqlc.arg(to_environment_id))))
UNION
SELECT tokens.name, CAST(1 AS BOOLEAN) FROM tokens
WHERE tokens.project_id = +sqlc.arg(project_id) AND (tokens.environment_id IS NULL OR tokens.environment_id = +sqlc.arg(environment_id))
  AND tokens.revoked_at IS NULL AND (tokens.expires_at IS NULL OR tokens.expires_at > +sqlc.arg(now))
ORDER BY 1;
