-- name: CreateServer :one
-- A new server builds and scans images for the kinds it accepts (a
-- builder that accepts production may build and scan production's).
INSERT INTO servers (name, accepts_production, accepts_non_production, builder, local, status, last_seen_at, version, builds_production, scans_production)
VALUES (sqlc.arg(name), sqlc.arg(accepts_production), sqlc.arg(accepts_non_production), sqlc.arg(builder), sqlc.arg(local), 'online',
    sqlc.arg(last_seen_at), sqlc.arg(version), sqlc.arg(accepts_production), sqlc.arg(accepts_production))
RETURNING *;

-- name: TouchLocalServer :one
-- Marks the control plane's own server online at start. Whether it
-- builds is Dock's setting (ADR 0113), not its config file's.
UPDATE servers SET status = 'online', last_seen_at = ?, version = ? WHERE id = +?
RETURNING *;

-- name: GetLocalServer :one
SELECT * FROM servers WHERE local = 1 ORDER BY id LIMIT 1;

-- name: GetServer :one
SELECT * FROM servers WHERE id = +?;

-- name: GetServerByName :one
SELECT * FROM servers WHERE name = +?;

-- name: ListServers :many
SELECT * FROM servers ORDER BY id;

-- name: UpdateServerPlacement :one
UPDATE servers SET accepts_production = ?, accepts_non_production = ?, disabled_for_placement = ?
WHERE id = +?
RETURNING *;

-- name: RenameServer :one
-- Renames a server. Everything else refers to it by ID; the unique index
-- on name refuses a name another server has.
UPDATE servers SET name = sqlc.arg(name) WHERE id = +sqlc.arg(id)
RETURNING *;

-- name: RenameServerTunnel :exec
-- Keeps the name a server's Cloudflare tunnel row shows in messages in
-- step with a rename, once the tunnel exists: until then makeTunnel
-- finds an interrupted creation by a name made from server_name.
UPDATE cloudflare_tunnels SET server_name = sqlc.arg(name) WHERE server_id = +sqlc.arg(server_id) AND tunnel_id != '';

-- name: SetServerMemory :exec
UPDATE servers SET memory_bytes = ? WHERE id = +? AND memory_bytes != +?;

-- ListServerLoads is what runs on every server in one query:
-- placed_projects are the live projects placed on it, which placement
-- weighs next to its memory (ListServerMemory). environments and projects
-- count what is live there now: archived environments (closed previews)
-- and archived projects aren't. orgs is the slugs of the organizations
-- the server is limited to, comma-separated.
-- running_services and running_limits_mb are what people see: services
-- with a live release that aren't stopped or asleep, and their limits.
-- name: ListServerLoads :many
SELECT
    sqlc.embed(servers),
    CAST((SELECT count(DISTINCT pp.project_id)
     FROM project_placements pp JOIN projects p ON p.id = pp.project_id
     WHERE pp.server_id = servers.id AND p.archived_at IS NULL) AS INTEGER) AS placed_projects,
    CAST((SELECT count(DISTINCT e.project_id)
     FROM environments e JOIN projects p ON p.id = e.project_id
     WHERE e.server_id = servers.id AND e.archived_at IS NULL AND p.archived_at IS NULL) AS INTEGER) AS projects,
    CAST((SELECT count(*)
     FROM environments e JOIN projects p ON p.id = e.project_id
     WHERE e.server_id = servers.id AND e.archived_at IS NULL AND p.archived_at IS NULL) AS INTEGER) AS environments,
    CAST((SELECT count(*)
     FROM environments e JOIN services sv ON sv.environment_id = e.id
     JOIN releases r ON r.service_id = sv.id AND r.status = 'active'
     WHERE e.server_id = servers.id AND e.asleep_at IS NULL AND sv.archived_at IS NULL AND sv.stopped_at IS NULL) AS INTEGER) AS running_services,
    CAST((SELECT coalesce(sum(CASE WHEN sv.memory_mb > 0 THEN sv.memory_mb ELSE sqlc.arg(default_memory_mb) END), 0)
     FROM environments e JOIN services sv ON sv.environment_id = e.id
     JOIN releases r ON r.service_id = sv.id AND r.status = 'active'
     WHERE e.server_id = servers.id AND e.asleep_at IS NULL AND sv.archived_at IS NULL AND sv.stopped_at IS NULL) AS INTEGER) AS running_limits_mb,
    CAST((SELECT coalesce(group_concat(o.slug), '') FROM server_orgs so JOIN orgs o ON o.id = so.org_id
     WHERE so.server_id = servers.id AND o.deleted_at IS NULL) AS TEXT) AS orgs
FROM servers ORDER BY servers.id;

-- name: GetPlacement :one
SELECT * FROM project_placements WHERE project_id = +? AND kind = +?;

-- name: ListPlacements :many
SELECT * FROM project_placements WHERE project_id = +? ORDER BY kind;

-- name: ListServerPlacements :many
SELECT sqlc.embed(project_placements), projects.name AS project_name
FROM project_placements JOIN projects ON projects.id = project_placements.project_id
WHERE project_placements.server_id = +? AND projects.archived_at IS NULL
ORDER BY projects.name, project_placements.kind;

-- UnpinPlacement leaves the pinned placement of a kind the project has
-- environments of as one Dock chose; DropUnusedPin drops one it has none of.
-- name: UnpinPlacement :execrows
UPDATE project_placements SET pinned = 0 WHERE project_id = +? AND kind = +? AND pinned = 1;

-- name: DropUnusedPin :execrows
DELETE FROM project_placements WHERE project_placements.project_id = +sqlc.arg(project_id) AND project_placements.kind = +sqlc.arg(kind) AND pinned = 1
  AND NOT EXISTS (SELECT 1 FROM environments e WHERE e.project_id = +sqlc.arg(project_id) AND e.kind = +sqlc.arg(kind));

-- name: UpsertPlacement :exec
INSERT INTO project_placements (project_id, kind, server_id, pinned) VALUES (?, ?, ?, ?)
ON CONFLICT (project_id, kind) DO UPDATE SET server_id = excluded.server_id, pinned = excluded.pinned;

-- name: CountKindEnvironments :one
SELECT count(*) FROM environments WHERE project_id = +? AND kind = +? AND archived_at IS NULL;

-- name: ListServerEnvironments :many
SELECT environments.id, environments.project_id, environments.name, environments.kind,
    projects.org_id, projects.name AS project_name
FROM environments JOIN projects ON projects.id = environments.project_id
WHERE environments.server_id = +? AND projects.archived_at IS NULL AND environments.archived_at IS NULL
ORDER BY environments.project_id, environments.name;

-- ListServerServiceScopes is every service in an environment on a
-- server but archived ones, with its environment's project and org: the
-- trace forwarder keeps only spans whose org, project, environment and
-- service are one live service's on the server that sent them, so an
-- archived service's tokens send nothing.
-- name: ListServerServiceScopes :many
SELECT services.id, services.environment_id, environments.project_id, projects.org_id
FROM environments
JOIN services ON services.environment_id = environments.id
JOIN projects ON projects.id = environments.project_id
WHERE environments.server_id = +? AND services.archived_at IS NULL;

-- name: CreateProject :one
INSERT INTO projects (org_id, name) VALUES (?, ?) RETURNING *;

-- name: CreateDatabaseProject :one
-- A project that holds a shared database.
INSERT INTO projects (org_id, name, kind) VALUES (?, ?, 'database') RETURNING *;

-- name: GetProjectByName :one
SELECT * FROM projects WHERE org_id = +? AND name = +?;

-- name: GetProject :one
SELECT * FROM projects WHERE id = +?;

-- name: ListProjects :many
-- The org's projects, and those that hold a shared database (kind).
SELECT * FROM projects WHERE org_id = +? ORDER BY name;

-- name: CreateEnvironment :one
INSERT INTO environments (project_id, name, kind, server_id) VALUES (?, ?, ?, ?) RETURNING *;

-- name: GetEnvironmentByName :one
SELECT * FROM environments WHERE project_id = +? AND name = +?;

-- name: GetEnvironment :one
SELECT * FROM environments WHERE id = +?;

-- name: ListEnvironments :many
-- A project's environments, archived ones (closed previews) left out.
SELECT * FROM environments WHERE project_id = +? AND archived_at IS NULL ORDER BY name;

-- SetEnvironmentLock locks (locked_at set) or unlocks (NULL) an
-- environment, or opens a locked one until open_until (ADR 0044).
-- name: SetEnvironmentLock :one
UPDATE environments SET locked_at = ?, locked_by = ?, lock_reason = ?, open_until = ?, lock_people = ?
WHERE id = +? RETURNING *;

-- name: ArchiveProject :exec
UPDATE projects SET archived_at = ? WHERE id = +? AND archived_at IS NULL;

-- name: RenameProject :one
UPDATE projects SET name = ? WHERE id = +? RETURNING *;

-- name: RenameEnvironment :one
UPDATE environments SET name = ? WHERE id = +? RETURNING *;

-- ListEnvironmentLocks lists every locked environment of a live project
-- with its org, for refusing tokens account changes while one holds (ADR
-- 0044). Rare admin calls on a small table: a scan, no index.
-- name: ListEnvironmentLocks :many
SELECT p.org_id, e.locked_at, e.open_until
FROM environments e JOIN projects p ON p.id = e.project_id
WHERE e.locked_at IS NOT NULL AND p.archived_at IS NULL;
