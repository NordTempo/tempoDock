-- name: GetServiceAccess :one
SELECT * FROM service_access WHERE service_id = +?;

-- name: ListEnvironmentAccess :many
-- An environment's protected services: what its export writes and a
-- project file's plan compares.
SELECT service_access.service_id, service_access.mode FROM service_access
JOIN services ON services.id = service_access.service_id
WHERE services.environment_id = +?;

-- name: SetServiceAccess :exec
INSERT INTO service_access (service_id, mode, username, password_hash, key, updated_by, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (service_id) DO UPDATE SET
    mode = excluded.mode, username = excluded.username, password_hash = excluded.password_hash,
    key = excluded.key, updated_by = excluded.updated_by, updated_at = excluded.updated_at;

-- name: DeleteServiceAccess :exec
DELETE FROM service_access WHERE service_id = +?;
