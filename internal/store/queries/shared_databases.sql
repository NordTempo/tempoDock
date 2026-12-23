-- name: ListSharedDatabases :many
-- The databases inside a shared database's server.
SELECT * FROM shared_databases WHERE service_id = +? ORDER BY name;

-- name: CreateSharedDatabase :one
INSERT INTO shared_databases (service_id, name) VALUES (?, ?) RETURNING *;

-- name: DeleteUnusedSharedDatabase :exec
DELETE FROM shared_databases
WHERE shared_databases.id = +? AND NOT EXISTS (SELECT 1 FROM database_connections WHERE database_connections.database_id = shared_databases.id);

-- name: ListDatabaseConnections :many
-- The connections to a shared database's server that are in use: an
-- archived project's or environment's are not.
SELECT sqlc.embed(database_connections), shared_databases.name AS data, sqlc.embed(environments), sqlc.embed(projects)
FROM shared_databases
JOIN database_connections ON database_connections.database_id = shared_databases.id
JOIN environments ON environments.id = database_connections.environment_id
JOIN projects ON projects.id = environments.project_id
WHERE shared_databases.service_id = +? AND environments.archived_at IS NULL AND projects.archived_at IS NULL
ORDER BY database_connections.id;

-- name: ListEnvironmentConnections :many
-- An environment's connections to shared databases, with the service each
-- one's server is.
SELECT sqlc.embed(database_connections), shared_databases.name AS data, sqlc.embed(services)
FROM database_connections
JOIN shared_databases ON shared_databases.id = database_connections.database_id
JOIN services ON services.id = shared_databases.service_id
WHERE database_connections.environment_id = +?
ORDER BY database_connections.id;

-- name: ListProjectConnections :many
-- A project's connections to shared databases, with the project and
-- environment each one's server is in.
SELECT sqlc.embed(database_connections), shared_databases.name AS data, projects.name AS server_project, environments.name AS server_environment
FROM environments AS mine
JOIN database_connections ON database_connections.environment_id = mine.id
JOIN shared_databases ON shared_databases.id = database_connections.database_id
JOIN services ON services.id = shared_databases.service_id
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
WHERE mine.project_id = +?
ORDER BY database_connections.id;

-- name: ListConnectedProjects :many
-- Which environments the organization's shared databases are used by.
SELECT shared_databases.service_id, sqlc.embed(environments), sqlc.embed(projects)
FROM projects
JOIN environments ON environments.project_id = projects.id
JOIN database_connections ON database_connections.environment_id = environments.id
JOIN shared_databases ON shared_databases.id = database_connections.database_id
WHERE projects.org_id = +? AND projects.archived_at IS NULL AND environments.archived_at IS NULL
ORDER BY projects.name;

-- name: CreateDatabaseConnection :one
INSERT INTO database_connections (database_id, environment_id, name, host, access, login, password, connection_limit, created_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: DeleteDatabaseConnection :exec
DELETE FROM database_connections WHERE id = +?;

-- name: ListSharedServices :many
-- The services that are shared databases.
SELECT services.id FROM projects
JOIN environments ON environments.project_id = projects.id
JOIN services ON services.environment_id = environments.id
WHERE projects.kind = 'database' AND projects.archived_at IS NULL AND environments.archived_at IS NULL AND services.archived_at IS NULL
ORDER BY services.id;
