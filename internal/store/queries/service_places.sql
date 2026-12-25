-- name: AddServicePlace :exec
INSERT INTO service_places (service_id, environment_id, name, next_release, since, left_at) VALUES (?, ?, ?, ?, ?, ?);

-- name: ListServicePlaces :many
-- The names a service had before, oldest first.
SELECT * FROM service_places WHERE service_id = +? ORDER BY id;

-- name: ListEnvironmentPlaces :many
-- The names an environment's services had before, oldest first.
SELECT * FROM service_places WHERE environment_id = +? ORDER BY id;

-- name: ListProjectPlaces :many
-- The names a project's services had before, oldest first.
SELECT service_places.* FROM service_places
JOIN environments ON environments.id = service_places.environment_id
WHERE environments.project_id = +? ORDER BY service_places.id;
