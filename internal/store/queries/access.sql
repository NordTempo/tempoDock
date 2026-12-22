-- name: GetServiceAccess :one
SELECT * FROM service_access WHERE service_id = +?;

-- name: ListEnvironmentAccess :many
-- An environment's protected services, for a project file's plan and
-- its staged changes.
SELECT service_access.service_id, service_access.mode FROM service_access
JOIN services ON services.id = service_access.service_id
WHERE services.environment_id = +?;

-- name: ListProjectLogins :many
-- A project's services behind a Dock login, for its export.
SELECT service_access.service_id FROM service_access
JOIN services ON services.id = service_access.service_id
JOIN environments ON environments.id = services.environment_id
WHERE environments.project_id = +? AND service_access.mode = 'login';

-- name: SetServiceAccess :exec
INSERT INTO service_access (service_id, mode, username, password_hash, key, updated_by, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (service_id) DO UPDATE SET
    mode = excluded.mode, username = excluded.username, password_hash = excluded.password_hash,
    key = excluded.key, updated_by = excluded.updated_by, updated_at = excluded.updated_at;

-- name: DeleteServiceAccess :exec
DELETE FROM service_access WHERE service_id = +?;
