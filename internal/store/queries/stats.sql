-- ListStatsTargets lists the containers of active releases, with their
-- service, environment and server: what the stats collector samples,
-- leaving asleep environments out (their containers are stopped). By
-- server, then environment, so usage events group by environment.
-- name: ListStatsTargets :many
SELECT releases.container_id, releases.service_id, environments.server_id,
  services.environment_id, environments.project_id
FROM releases
JOIN services ON services.id = releases.service_id
JOIN environments ON environments.id = services.environment_id
WHERE releases.status = 'active' AND releases.container_id != '' AND environments.asleep_at IS NULL
ORDER BY environments.server_id, services.environment_id;

-- ListStatsNames names the services ListStatsTargets lists, with their
-- org and project, for usage events and memory breakdowns. The collector
-- reads them only when its set of services changes; the bus has the names
-- of projects renamed since, and a changed org slug has them read again.
-- name: ListStatsNames :many
SELECT services.id, projects.org_id, orgs.slug AS org_slug, projects.id AS project_id, projects.name AS project_name, environments.id AS environment_id, environments.name AS environment_name, services.name AS service_name
FROM releases
JOIN services ON services.id = releases.service_id
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
JOIN orgs ON orgs.id = projects.org_id
WHERE releases.status = 'active' AND releases.container_id != '' AND environments.asleep_at IS NULL;

-- name: AddServerStats :exec
INSERT OR REPLACE INTO server_stats (res, at, server_id, cpu, memory, disk, load1) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: AddServiceStats :exec
INSERT OR REPLACE INTO service_stats (res, at, service_id, server_id, cpu, memory, io_read, io_write) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- DownsampleServerStats averages the 1-minute points of [from, to) into
-- one 10-minute point at from.
-- name: DownsampleServerStats :exec
INSERT OR REPLACE INTO server_stats (res, at, server_id, cpu, memory, disk, load1)
SELECT 600, sqlc.arg(from_at), m.server_id, CAST(avg(m.cpu) AS INTEGER), CAST(avg(m.memory) AS INTEGER), max(m.disk), CAST(avg(m.load1) AS INTEGER)
FROM server_stats AS m WHERE m.res = 60 AND m.at >= +sqlc.arg(from_at) AND m.at < +sqlc.arg(to_at)
GROUP BY m.server_id;

-- DownsampleServiceStats does the same for services. The point of one that
-- changed servers in that time has server -1.
-- name: DownsampleServiceStats :exec
INSERT OR REPLACE INTO service_stats (res, at, service_id, server_id, cpu, memory, io_read, io_write)
SELECT 600, sqlc.arg(from_at), m.service_id, CASE WHEN min(m.server_id) = max(m.server_id) THEN max(m.server_id) ELSE -1 END, CAST(avg(m.cpu) AS INTEGER), CAST(avg(m.memory) AS INTEGER), CAST(avg(m.io_read) AS INTEGER), CAST(avg(m.io_write) AS INTEGER)
FROM service_stats AS m WHERE m.res = 60 AND m.at >= +sqlc.arg(from_at) AND m.at < +sqlc.arg(to_at)
GROUP BY m.service_id;

-- name: PruneServerStats :exec
DELETE FROM server_stats WHERE res = +? AND at < +?;

-- name: PruneServiceStats :exec
DELETE FROM service_stats WHERE res = +? AND at < +?;

-- name: ListServerStats :many
SELECT at, cpu, memory, disk, load1 FROM server_stats
WHERE res = +? AND at >= +? AND server_id = +? ORDER BY at;

-- ListServiceStats is a service's points since at, oldest first. A time's
-- rows hold every service's, so it steps from one point to the next, res
-- seconds on, and reads only the service's own row. Where the service has
-- none it steps to the next time any service has.
-- name: ListServiceStats :many
WITH RECURSIVE steps AS (
  SELECT min(f.at) AS next, 0 AS at, 0 AS cpu, 0 AS memory, 0 AS io_read, 0 AS io_write FROM service_stats AS f WHERE f.res = +sqlc.arg(res) AND f.at >= +sqlc.arg(at)
  UNION ALL
  SELECT CASE WHEN s.at IS NULL
      THEN (SELECT min(n.at) FROM service_stats AS n WHERE n.res = +sqlc.arg(res) AND n.at > steps.next)
      ELSE s.at + s.res END,
    s.at, s.cpu, s.memory, s.io_read, s.io_write
  FROM steps LEFT JOIN service_stats AS s ON s.res = +sqlc.arg(res) AND s.at = steps.next AND s.service_id = +sqlc.arg(service_id)
  WHERE steps.next IS NOT NULL
)
SELECT at, cpu, memory, io_read, io_write FROM steps WHERE at > 0 ORDER BY at;

-- ListServerMemory is what each server used at every point since a time:
-- the 10-minute ones and, for what they don't cover yet, the 1-minute ones
-- since recent.
-- name: ListServerMemory :many
SELECT t.res, t.at, t.server_id, t.memory FROM server_stats t WHERE t.res = 600 AND t.at >= +sqlc.arg(since)
UNION ALL
SELECT m.res, m.at, m.server_id, m.memory FROM server_stats m WHERE m.res = 60 AND m.at >= +sqlc.arg(recent);

-- ListServiceMemory is what each service used at the same points, and the
-- server it ran on then, -1 if it changed servers during the point.
-- name: ListServiceMemory :many
SELECT t.res, t.at, t.service_id, t.server_id, t.memory FROM service_stats t WHERE t.res = 600 AND t.at >= +sqlc.arg(since)
UNION ALL
SELECT m.res, m.at, m.service_id, m.server_id, m.memory FROM service_stats m WHERE m.res = 60 AND m.at >= +sqlc.arg(recent);

-- ListServiceLimits is every live service with its memory limit and the
-- server it is on.
-- name: ListServiceLimits :many
SELECT services.id, services.memory_mb, services.created_at, environments.server_id
FROM services JOIN environments ON environments.id = services.environment_id
WHERE services.archived_at IS NULL;
