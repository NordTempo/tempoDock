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
DELETE FROM org_environment_servers WHERE org_id = +? AND name = +?;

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

-- name: UnpinClosedServer :exec
-- Ends the pins to a server of the organizations that may no longer use it.
UPDATE project_placements SET pinned = 0
WHERE project_placements.server_id = +sqlc.arg(server_id) AND pinned = 1
  AND project_id NOT IN (SELECT projects.id FROM projects JOIN server_orgs ON server_orgs.org_id = projects.org_id
    WHERE server_orgs.server_id = +sqlc.arg(server_id));
