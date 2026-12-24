-- name: SeedOrgEnvironments :exec
-- The environments every organization has: production, and previews for
-- the previews of pull requests.
INSERT INTO org_environments (org_id, name) VALUES (sqlc.arg(org_id), 'production'), (sqlc.arg(org_id), 'previews');

-- name: ListDefinedEnvironments :many
-- The environments an organization defines (ListOrgEnvironments: the ones
-- its projects have).
SELECT * FROM org_environments WHERE org_id = +? ORDER BY name;

-- name: GetOrgEnvironment :one
SELECT * FROM org_environments WHERE org_id = +? AND name = +?;

-- name: ListOrgEnvironmentServers :many
-- The servers an organization's environments were given by name.
SELECT * FROM org_environment_servers WHERE org_id = +? ORDER BY name, server_id;

-- name: UpsertOrgEnvironment :exec
-- Follow it with ClearOrgEnvironmentServers and AddOrgEnvironmentServer
-- in one transaction.
INSERT INTO org_environments (org_id, name, any_server) VALUES (?, ?, ?)
ON CONFLICT (org_id, name) DO UPDATE SET any_server = excluded.any_server;

-- name: ClearOrgEnvironmentServers :exec
-- Keeps the servers closed to the organization, which hold again once
-- opened, unless it now runs the environment on any.
DELETE FROM org_environment_servers
WHERE org_environment_servers.org_id = +sqlc.arg(org_id) AND org_environment_servers.name = +sqlc.arg(name)
  AND (EXISTS (SELECT 1 FROM org_environments oe WHERE oe.org_id = org_environment_servers.org_id AND oe.name = org_environment_servers.name AND oe.any_server = 1)
    OR EXISTS (SELECT 1 FROM servers s WHERE s.id = org_environment_servers.server_id AND (s.all_orgs = 1
      OR EXISTS (SELECT 1 FROM server_orgs so WHERE so.server_id = s.id AND so.org_id = org_environment_servers.org_id))));

-- name: AddOrgEnvironmentServer :exec
INSERT INTO org_environment_servers (org_id, name, server_id) VALUES (?, ?, ?);

-- name: DeleteOrgEnvironment :execrows
DELETE FROM org_environments WHERE org_id = +? AND name = +?;

-- name: ListServersClosedToOrg :many
-- The servers an organization may not use.
SELECT id FROM servers
WHERE all_orgs = 0
  AND NOT EXISTS (SELECT 1 FROM server_orgs WHERE server_orgs.server_id = servers.id AND server_orgs.org_id = +sqlc.arg(org_id));

-- name: SetServerAllOrgs :exec
UPDATE servers SET all_orgs = ? WHERE id = +?;

-- name: ClearServerOrgs :exec
DELETE FROM server_orgs WHERE server_id = +?;

-- name: AddServerOrg :exec
INSERT INTO server_orgs (server_id, org_id) VALUES (?, ?) ON CONFLICT DO NOTHING;

-- name: DropClosedServerEnvironments :exec
-- Takes a server off the environments of the organizations that may no
-- longer use it.
DELETE FROM org_environment_servers
WHERE org_environment_servers.server_id = +sqlc.arg(server_id)
  AND org_environment_servers.org_id NOT IN (SELECT server_orgs.org_id FROM server_orgs WHERE server_orgs.server_id = +sqlc.arg(server_id));

-- name: DropClosedServerProjects :exec
-- Stops keeping projects' environments on a server their organization may
-- no longer use.
DELETE FROM project_environment_servers
WHERE project_environment_servers.server_id = +sqlc.arg(server_id)
  AND project_id NOT IN (SELECT projects.id FROM projects JOIN server_orgs ON server_orgs.org_id = projects.org_id
    WHERE server_orgs.server_id = +sqlc.arg(server_id));

-- name: ListEnvironmentsOfServers :many
-- What runs on servers, by organization and environment: every environment
-- an organization runs on a server (listed), and every one live there with
-- the projects that have it. Previews go by the line that stands for them.
SELECT CAST(server_id AS INTEGER) AS server_id, orgs.slug AS org, orgs.name AS org_name, CAST(runs.name AS TEXT) AS name,
    CAST(max(listed) AS INTEGER) AS listed, CAST(coalesce(group_concat(DISTINCT project), '') AS TEXT) AS projects
FROM (
    SELECT s.id AS server_id, oe.org_id, oe.name, 1 AS listed, NULL AS project
    FROM org_environments oe JOIN servers s
    WHERE (s.all_orgs = 1 OR EXISTS (SELECT 1 FROM server_orgs so WHERE so.server_id = s.id AND so.org_id = oe.org_id))
      AND (oe.any_server = 1 OR EXISTS (SELECT 1 FROM org_environment_servers oes
        WHERE oes.org_id = oe.org_id AND oes.name = oe.name AND oes.server_id = s.id))
    UNION ALL
    SELECT e.server_id, p.org_id, CASE WHEN e.preview THEN 'previews' ELSE e.name END, 0, p.name
    FROM environments e JOIN projects p ON p.id = e.project_id
    WHERE e.archived_at IS NULL AND p.archived_at IS NULL
) AS runs JOIN orgs ON orgs.id = runs.org_id
WHERE orgs.deleted_at IS NULL
GROUP BY server_id, orgs.id, runs.name
ORDER BY server_id, orgs.name, runs.name != 'production', runs.name = 'previews', runs.name;
