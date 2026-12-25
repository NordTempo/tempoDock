-- name: AddServicePlace :exec
INSERT INTO service_places (service_id, environment_id, name, next_release, since, left_at) VALUES (?, ?, ?, ?, ?, ?);

-- name: ListServicePlaces :many
-- The names a service had before, oldest first.
SELECT * FROM service_places WHERE service_id = +? ORDER BY id;

-- name: ListEnvironmentPlaces :many
-- The names services had before in an environment, and those its own had
-- anywhere, oldest first.
SELECT * FROM service_places
WHERE service_places.environment_id = +sqlc.arg(environment_id) OR service_id IN (SELECT id FROM services WHERE services.environment_id = +sqlc.arg(environment_id))
ORDER BY id;

-- name: ListProjectPlaces :many
-- The names a project's services had before, oldest first.
SELECT service_places.* FROM service_places
JOIN environments ON environments.id = service_places.environment_id
WHERE environments.project_id = +? ORDER BY service_places.id;
