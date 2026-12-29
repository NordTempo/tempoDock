-- name: ListSharedDatabases :many
-- The databases inside a shared database's server.
SELECT * FROM shared_databases WHERE service_id = +? ORDER BY name;

-- name: CreateSharedDatabase :one
INSERT INTO shared_databases (service_id, name, preview) VALUES (?, ?, ?) RETURNING *;

-- name: ListEndedPreviewDatabases :many
-- The databases inside shared ones whose preview is closed, or that are
-- discarded.
SELECT * FROM shared_databases
WHERE preview = 1 AND NOT EXISTS (
    SELECT 1 FROM database_connections JOIN environments ON environments.id = database_connections.environment_id
    WHERE database_connections.database_id = shared_databases.id AND environments.archived_at IS NULL
);

-- name: DiscardSharedDatabase :exec
-- Has a database deleted like a closed preview's, unless an environment is
-- connected to it.
UPDATE shared_databases SET preview = 1
WHERE shared_databases.id = +? AND NOT EXISTS (SELECT 1 FROM database_connections WHERE database_connections.database_id = shared_databases.id);

-- name: DeletePreviewDatabase :exec
DELETE FROM shared_databases WHERE id = +? AND preview = 1;

-- name: DeleteUnusedSharedDatabase :exec
DELETE FROM shared_databases
WHERE shared_databases.id = +? AND NOT EXISTS (SELECT 1 FROM database_connections WHERE database_connections.database_id = shared_databases.id);

-- name: ListDatabaseConnections :many
-- The connections to a shared database's server that are in use: an
-- archived project's or environment's are not.
SELECT sqlc.embed(database_connections), shared_databases.name AS data, shared_databases.created_at AS data_created_at, sqlc.embed(environments), sqlc.embed(projects)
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

-- name: CreateConnectionPlace :exec
-- Notes a name a connection that ends now had in its environment.
INSERT INTO connection_places (environment_id, name, since, left_at) VALUES (?, ?, ?, ?);

-- name: ListConnectionPlaces :many
-- The names connections had that an environment has no more, oldest first.
SELECT * FROM connection_places WHERE environment_id = +? ORDER BY id;

-- name: RenewDatabaseLogin :execrows
-- Gives a connection a new login beside the one it has, unless there is an
-- old one already.
UPDATE database_connections SET old_login = login, login = sqlc.arg(login), password = sqlc.arg(password), password_set_at = sqlc.arg(password_set_at)
WHERE id = sqlc.arg(id) AND old_login = '';

-- name: AddReplacedDatabaseLogin :exec
INSERT INTO replaced_database_logins (connection_id, login, password) VALUES (?, ?, ?);

-- name: ListReplacedDatabaseLogins :many
-- The logins an environment's connections had before the ones they have.
SELECT replaced_database_logins.login, replaced_database_logins.password, sqlc.embed(database_connections)
FROM replaced_database_logins
JOIN database_connections ON database_connections.id = replaced_database_logins.connection_id
WHERE database_connections.environment_id = +?
ORDER BY replaced_database_logins.id;

-- name: GetReplacedDatabasePassword :one
SELECT password FROM replaced_database_logins WHERE connection_id = +? AND login = +?;

-- name: SetConnectionLimit :exec
UPDATE database_connections SET connection_limit = ? WHERE id = +?;

-- name: ForgetOldDatabaseLogin :execrows
UPDATE database_connections SET old_login = '' WHERE id = ? AND old_login = sqlc.arg(login);

-- name: ListOldDatabaseLogins :many
-- The connections that have an old login too, with the server's service.
SELECT sqlc.embed(database_connections), shared_databases.service_id
FROM database_connections
JOIN shared_databases ON shared_databases.id = database_connections.database_id
WHERE database_connections.old_login <> ''
ORDER BY database_connections.id;

-- name: CountDataConnections :one
-- How many environments have a connection to a database, archived ones too.
SELECT COUNT(*) FROM database_connections WHERE database_id = +?;

-- name: ListSharedServices :many
-- The services that are shared databases.
SELECT services.id FROM projects
JOIN environments ON environments.project_id = projects.id
JOIN services ON services.environment_id = environments.id
WHERE projects.kind = 'database' AND projects.archived_at IS NULL AND environments.archived_at IS NULL AND services.archived_at IS NULL
ORDER BY services.id;

-- name: StartDatabaseMove :exec
INSERT INTO database_moves (connection_id, service_id, moves_out) VALUES (?, ?, ?);

-- name: SwitchDatabaseMove :one
-- Says that the services switch from now on, and answers with the newest
-- release of the environment from before. (An id of another project's could
-- be given out again once that is deleted.)
UPDATE database_moves SET switched_after = (
    SELECT coalesce(max(releases.id), 0) FROM releases
    JOIN services ON services.id = releases.service_id
    JOIN database_connections ON database_connections.environment_id = services.environment_id
    WHERE database_connections.id = database_moves.connection_id
) WHERE connection_id = +?
RETURNING switched_after;

-- name: EndDatabaseMove :exec
DELETE FROM database_moves WHERE connection_id = +?;

-- name: GetDatabaseMove :one
SELECT * FROM database_moves WHERE connection_id = +?;

-- name: ListDatabaseMoves :many
-- What is on its way, with the environment whose data it is.
SELECT sqlc.embed(database_moves), sqlc.embed(database_connections)
FROM database_moves
JOIN database_connections ON database_connections.id = database_moves.connection_id
ORDER BY database_moves.connection_id;
