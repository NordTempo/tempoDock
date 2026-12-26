-- name: NextReleaseNumber :one
SELECT CAST(coalesce(max(number), 0) + 1 AS INTEGER) AS next FROM releases WHERE service_id = +?;

-- name: CreateRelease :one
INSERT INTO releases (service_id, number, source, from_release, image_ref, image_id, image_digest, built_on_server_id, config, host_port, created_by, carried, security_headers)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetRelease :one
SELECT * FROM releases WHERE id = +?;

-- name: GetReleaseByNumber :one
SELECT * FROM releases WHERE service_id = +? AND number = +?;

-- name: GetActiveRelease :one
SELECT * FROM releases WHERE service_id = +? AND status = 'active';

-- name: GetReplacedRelease :one
-- The release that served before release number of a service.
SELECT * FROM releases WHERE service_id = +? AND status = 'superseded' AND number < +? ORDER BY number DESC LIMIT 1;

-- name: ListRollbackTargets :many
-- The release a one-click rollback of each service goes back to: the
-- newest superseded one the active release isn't already a copy of, among
-- the 20 releases the UI lists (rollbackTarget there). A service with none
-- has no row.
SELECT r.service_id, r.number FROM services s
LEFT JOIN releases a ON a.service_id = s.id AND a.status = 'active'
JOIN releases r ON r.id = (
    SELECT o.id FROM releases o
    WHERE o.service_id = s.id AND o.status = 'superseded'
      AND o.number > (SELECT max(l.number) FROM releases l WHERE l.service_id = s.id) - 20
      AND NOT (o.number = coalesce(a.from_release, 0) AND o.image_id = a.image_id)
    ORDER BY o.number DESC LIMIT 1
)
WHERE s.id IN (sqlc.slice(ids));

-- name: GetInFlightRelease :one
SELECT * FROM releases
WHERE service_id = +? AND status IN ('queued', 'building', 'starting', 'health_checking');

-- name: ListReleases :many
SELECT * FROM releases WHERE service_id = +? ORDER BY number DESC LIMIT +?;

-- name: ListReleasesSince :many
-- A service's releases after number, oldest first: what a rollback to
-- number undoes.
SELECT * FROM releases WHERE service_id = +? AND number > +? ORDER BY number;

-- name: ListEnvironmentReleasesLiveSince :many
-- An environment's releases after the one with an ID that went live, with
-- those replaced since.
SELECT releases.* FROM releases
JOIN services ON services.id = releases.service_id
WHERE services.environment_id = +? AND releases.id > +? AND releases.status IN ('active', 'superseded')
ORDER BY releases.id;

-- name: ServingReleaseAt :one
-- The number of the release a service ran at a time: the last that went
-- live before it.
SELECT number FROM releases
WHERE service_id = +sqlc.arg(service_id) AND status IN ('active', 'superseded') AND finished_at < +sqlc.arg(at)
ORDER BY finished_at DESC LIMIT 1;

-- name: ListActiveReleases :many
SELECT * FROM releases WHERE status = 'active';

-- name: ListInFlightReleases :many
SELECT * FROM releases WHERE status IN ('queued', 'building', 'starting', 'health_checking');

-- name: SetReleaseStatus :exec
UPDATE releases SET status = ? WHERE id = +?;

-- name: SetReleaseValuesElsewhere :exec
UPDATE releases SET values_elsewhere = ? WHERE id = +?;

-- name: SetReleaseImage :exec
UPDATE releases SET image_ref = ?, image_id = ? WHERE id = +?;

-- name: SetReleaseContainer :exec
UPDATE releases SET container_id = ? WHERE id = +?;

-- name: FailRelease :exec
UPDATE releases SET status = 'failed', error = ?, error_code = ?, finished_at = ? WHERE id = +?;

-- name: SupersedeRelease :exec
UPDATE releases SET status = 'superseded' WHERE id = +? AND status = 'active';

-- name: ActivateRelease :exec
UPDATE releases SET status = 'active', finished_at = ? WHERE id = +?;

-- name: AddReleaseEvent :one
INSERT INTO release_events (release_id, message, created_at) VALUES (?, ?, ?) RETURNING *;

-- name: ListReleaseEvents :many
SELECT * FROM release_events WHERE release_id = +? ORDER BY id;

-- name: ListUsedHostPorts :many
-- Host ports held on one server. A release keeps its port until its
-- container is confirmed removed (ClearReleaseHostPort), so a container
-- that is still draining, or failed to stop, never shares it. An open
-- environment move holds the ports it reserved for the services it
-- starts there (ADR 0053).
SELECT releases.host_port FROM releases
JOIN services ON services.id = releases.service_id
JOIN environments ON environments.id = services.environment_id
WHERE environments.server_id = +sqlc.arg(server_id) AND releases.host_port > 0
UNION ALL
SELECT environment_move_services.host_port FROM environment_move_services
JOIN environment_moves ON environment_moves.id = environment_move_services.move_id
WHERE environment_moves.to_server_id = +sqlc.arg(server_id)
  AND environment_moves.status IN ('running', 'rolling_back') AND environment_move_services.host_port > 0
UNION ALL
-- A server forwarding a moved service keeps its old port (ADR 0063).
SELECT server_forwards.host_port FROM server_forwards WHERE server_forwards.server_id = +sqlc.arg(server_id);

-- name: ClearReleaseHostPort :exec
-- Frees a retired release's port once its containers are gone.
UPDATE releases SET host_port = 0 WHERE id = +? AND status IN ('failed', 'superseded');

-- name: ClearEnvironmentRetiredHostPorts :exec
-- Frees the ports an environment's failed and superseded releases hold
-- on the server it leaves (a move's switch): the sweep there counts only
-- the environments still on it.
UPDATE releases SET host_port = 0
WHERE host_port > 0 AND status IN ('failed', 'superseded')
  AND service_id IN (SELECT id FROM services WHERE environment_id = +?);

-- name: ListRetiredPortHolders :many
-- Failed or superseded releases on one server that still hold a host port.
SELECT releases.id FROM releases
JOIN services ON services.id = releases.service_id
JOIN environments ON environments.id = services.environment_id
WHERE environments.server_id = +? AND releases.host_port > 0
  AND releases.status IN ('failed', 'superseded');

-- name: ListProjectReleaseHeads :many
-- For every service in a project: its active, in-flight and latest
-- releases, and its last finished deploy (not a rollback or restart,
-- nor canceled: ADR 0086) when that one failed. A release in several of
-- these roles appears once per role.
WITH svc AS (
    SELECT services.id FROM services
    JOIN environments ON environments.id = services.environment_id
    WHERE environments.project_id = +?
)
SELECT releases.* FROM releases
WHERE releases.status = 'active' AND releases.service_id IN (SELECT id FROM svc)
UNION ALL
SELECT releases.* FROM releases
WHERE releases.status IN ('queued', 'building', 'starting', 'health_checking')
  AND releases.service_id IN (SELECT id FROM svc)
UNION ALL
SELECT releases.* FROM svc JOIN releases ON releases.service_id = svc.id
WHERE releases.number = (SELECT max(latest.number) FROM releases latest WHERE latest.service_id = svc.id)
UNION ALL
SELECT releases.* FROM svc JOIN releases ON releases.service_id = svc.id
WHERE releases.status = 'failed' AND releases.number = (
    SELECT d.number FROM releases d WHERE d.service_id = svc.id
      AND d.source NOT IN ('rollback', 'restart') AND d.status IN ('active', 'superseded', 'failed')
      AND d.error_code <> 'deploy_canceled'
    ORDER BY d.number DESC LIMIT 1);

-- name: ListEnvironmentActiveReleases :many
-- The active release number of every service in an environment that has one.
SELECT releases.service_id, releases.number FROM services
JOIN releases ON releases.service_id = services.id AND releases.status = 'active'
WHERE services.environment_id = +?;

-- name: SetReleaseLogsServer :exec
-- Records the server holding a release's log archive (ADR 0046).
UPDATE releases SET logs_server_id = ? WHERE id = +?;

-- name: ListDeployQueue :many
-- Every release deploying (queued through health checking) with its
-- service, environment, project and org, and the push waiting behind it
-- (pending_sha, ADR 0018): the deploy queue view's one read, every
-- org's, since another org's release can wait at the same builder. In
-- flight is a few releases, read from the partial index
-- releases_one_in_flight alone; unsorted, since ORDER BY id would scan
-- the table instead (the caller sorts).
SELECT r.id, r.number, r.status, r.source, r.from_release, r.created_by, r.created_at, r.commit_sha, r.commit_message, r.commit_author,
       s.id AS service_id, s.name AS service, e.id AS environment_id, e.name AS environment, e.kind AS environment_kind,
       p.id AS project_id, p.name AS project, o.id AS org_id, o.slug AS org,
       COALESCE(g.pending_sha, '') AS pending_sha, COALESCE(g.pending_message, '') AS pending_message, COALESCE(g.pending_author, '') AS pending_author
FROM releases r
JOIN services s ON s.id = r.service_id
JOIN environments e ON e.id = s.environment_id
JOIN projects p ON p.id = e.project_id
JOIN orgs o ON o.id = p.org_id
LEFT JOIN git_connections g ON g.service_id = s.id
WHERE r.status IN ('queued', 'building', 'starting', 'health_checking');
