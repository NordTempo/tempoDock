-- ListTrafficHosts maps the hostnames Caddy proxies to services (redirect
-- domains aren't counted, and unverified claims aren't proxied) and their server, for the traffic the minute
-- tick drains. The collector reads it again only when a drained hostname
-- is missing.
-- name: ListTrafficHosts :many
SELECT domains.hostname, CAST(0 AS BOOLEAN) AS by_path, domains.service_id, services.environment_id, environments.server_id, environments.project_id,
       projects.org_id, projects.name AS project_name, environments.name AS environment_name, services.name AS service_name
FROM domains
JOIN services ON services.id = domains.service_id
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
WHERE domains.redirect_to = '' AND domains.verified_at IS NOT NULL
UNION ALL
SELECT domains.hostname, CAST(1 AS BOOLEAN), domain_paths.service_id, services.environment_id, environments.server_id, environments.project_id,
       projects.org_id, projects.name, environments.name, services.name
FROM domain_paths
JOIN domains ON domains.id = domain_paths.domain_id
JOIN services ON services.id = domain_paths.service_id
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
WHERE domains.verified_at IS NOT NULL;

-- AddTraffic adds to a service's point: a new minute, or the hour so far.
-- name: AddTraffic :exec
INSERT INTO traffic_stats (service_id, res, at, requests, status_2xx, status_3xx, status_4xx, status_5xx, bytes, duration_ms, documents,
    lat0, lat1, lat2, lat3, lat4, lat5, lat6, lat7, lat8, lat9)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (service_id, res, at) DO UPDATE SET
    requests = requests + excluded.requests,
    status_2xx = status_2xx + excluded.status_2xx,
    status_3xx = status_3xx + excluded.status_3xx,
    status_4xx = status_4xx + excluded.status_4xx,
    status_5xx = status_5xx + excluded.status_5xx,
    bytes = bytes + excluded.bytes,
    duration_ms = duration_ms + excluded.duration_ms,
    documents = documents + excluded.documents,
    lat0 = lat0 + excluded.lat0, lat1 = lat1 + excluded.lat1, lat2 = lat2 + excluded.lat2, lat3 = lat3 + excluded.lat3,
    lat4 = lat4 + excluded.lat4, lat5 = lat5 + excluded.lat5, lat6 = lat6 + excluded.lat6, lat7 = lat7 + excluded.lat7,
    lat8 = lat8 + excluded.lat8, lat9 = lat9 + excluded.lat9;

-- name: AddTrafficPath :exec
INSERT INTO traffic_paths (service_id, at, method, path, requests, errors, lat0, lat1, lat2, lat3, lat4, lat5, lat6, lat7, lat8, lat9)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (service_id, at, method, path) DO UPDATE SET requests = requests + excluded.requests, errors = errors + excluded.errors,
    lat0 = lat0 + excluded.lat0, lat1 = lat1 + excluded.lat1, lat2 = lat2 + excluded.lat2, lat3 = lat3 + excluded.lat3,
    lat4 = lat4 + excluded.lat4, lat5 = lat5 + excluded.lat5, lat6 = lat6 + excluded.lat6, lat7 = lat7 + excluded.lat7,
    lat8 = lat8 + excluded.lat8, lat9 = lat9 + excluded.lat9;

-- TrimTrafficPaths keeps the 100 most requested paths of each service in
-- an hour that is over.
-- name: TrimTrafficPaths :exec
DELETE FROM traffic_paths
WHERE traffic_paths.at = +sqlc.arg(hour) AND (traffic_paths.service_id, traffic_paths.method, traffic_paths.path) IN (
    SELECT r.service_id, r.method, r.path FROM (
        SELECT p.service_id, p.method, p.path,
               row_number() OVER (PARTITION BY p.service_id ORDER BY p.requests DESC) AS n
        FROM traffic_paths AS p WHERE p.at = +sqlc.arg(hour)
    ) AS r WHERE r.n > 100
);

-- name: PruneTrafficStats :exec
DELETE FROM traffic_stats WHERE res = +? AND at < +?;

-- name: PruneTrafficPaths :exec
DELETE FROM traffic_paths WHERE at < +?;

-- name: ListTrafficStats :many
SELECT at, requests, status_2xx, status_3xx, status_4xx, status_5xx, bytes, duration_ms,
       lat0, lat1, lat2, lat3, lat4, lat5, lat6, lat7, lat8, lat9
FROM traffic_stats WHERE service_id = +? AND res = +? AND at >= +? ORDER BY at;

-- TrafficTotals adds up a service's hour points in a range of hours.
-- name: TrafficTotals :one
SELECT CAST(coalesce(sum(requests), 0) AS INTEGER) AS requests,
       CAST(coalesce(sum(status_2xx), 0) AS INTEGER) AS status_2xx,
       CAST(coalesce(sum(status_3xx), 0) AS INTEGER) AS status_3xx,
       CAST(coalesce(sum(status_4xx), 0) AS INTEGER) AS status_4xx,
       CAST(coalesce(sum(status_5xx), 0) AS INTEGER) AS status_5xx,
       CAST(coalesce(sum(bytes), 0) AS INTEGER) AS bytes,
       CAST(coalesce(sum(duration_ms), 0) AS INTEGER) AS duration_ms
FROM traffic_stats WHERE service_id = +sqlc.arg(service_id) AND res = 3600 AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until);

-- TopTrafficPaths is a service's most requested paths in a range of hours.
-- name: TopTrafficPaths :many
SELECT method, path, CAST(sum(requests) AS INTEGER) AS requests, CAST(sum(errors) AS INTEGER) AS errors,
       CAST(sum(lat0) AS INTEGER) AS lat0, CAST(sum(lat1) AS INTEGER) AS lat1, CAST(sum(lat2) AS INTEGER) AS lat2,
       CAST(sum(lat3) AS INTEGER) AS lat3, CAST(sum(lat4) AS INTEGER) AS lat4, CAST(sum(lat5) AS INTEGER) AS lat5,
       CAST(sum(lat6) AS INTEGER) AS lat6, CAST(sum(lat7) AS INTEGER) AS lat7, CAST(sum(lat8) AS INTEGER) AS lat8,
       CAST(sum(lat9) AS INTEGER) AS lat9
FROM traffic_paths WHERE service_id = +sqlc.arg(service_id) AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
GROUP BY method, path ORDER BY 3 DESC, path, method LIMIT +sqlc.arg(lim);

-- AddTrafficBot adds to a bot's requests to a service in an hour.
-- name: AddTrafficBot :exec
INSERT INTO traffic_bots (service_id, at, bot, requests, bytes, refused, slowed) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (service_id, at, bot) DO UPDATE SET requests = requests + excluded.requests, bytes = bytes + excluded.bytes,
    refused = refused + excluded.refused, slowed = slowed + excluded.slowed;

-- name: PruneTrafficBots :exec
DELETE FROM traffic_bots WHERE at < +?;

-- TrafficBots is each bot's requests to a service in a range of hours,
-- most first, with those crawler rules refused and slowed.
-- name: TrafficBots :many
SELECT bot, CAST(sum(requests) AS INTEGER) AS requests, CAST(sum(bytes) AS INTEGER) AS bytes,
       CAST(sum(refused) AS INTEGER) AS refused, CAST(sum(slowed) AS INTEGER) AS slowed
FROM traffic_bots WHERE service_id = +sqlc.arg(service_id) AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
GROUP BY bot ORDER BY 2 DESC, bot LIMIT +sqlc.arg(lim);

-- TrafficBotDays is a service's requests per UTC day in a range of hours:
-- from bots, and all of them (the hour points).
-- name: TrafficBotDays :many
SELECT d.day, CAST(coalesce(b.requests, 0) AS INTEGER) AS bots, CAST(d.requests AS INTEGER) AS requests
FROM (SELECT ts.at - ts.at % 86400 AS day, sum(ts.requests) AS requests FROM traffic_stats AS ts
      WHERE ts.service_id = +sqlc.arg(service_id) AND ts.res = 3600 AND ts.at >= +sqlc.arg(since) AND ts.at < +sqlc.arg(until)
      GROUP BY 1) AS d
LEFT JOIN (SELECT tb.at - tb.at % 86400 AS day, sum(tb.requests) AS requests FROM traffic_bots AS tb
           WHERE tb.service_id = +sqlc.arg(service_id) AND tb.at >= +sqlc.arg(since) AND tb.at < +sqlc.arg(until)
           GROUP BY 1) AS b ON b.day = d.day
ORDER BY d.day;

-- TrafficDocuments is the pages browsers loaded from a service in a range
-- of hours (ADR 0119), counted from the first hour that has any: hours
-- before it were counted by a node or proxy config without them.
-- name: TrafficDocuments :one
SELECT CAST(coalesce(sum(documents), 0) AS INTEGER) AS documents, CAST(coalesce(min(at), 0) AS INTEGER) AS since
FROM traffic_stats
WHERE service_id = +sqlc.arg(service_id) AND res = 3600 AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until) AND documents > 0;

-- OrgTrafficHours is each environment's requests per hour since a time,
-- across its services, for the Projects page's traffic lines.
-- name: OrgTrafficHours :many
SELECT environments.project_id, services.environment_id, traffic_stats.at,
       CAST(sum(traffic_stats.requests) AS INTEGER) AS requests
FROM traffic_stats
JOIN services ON services.id = traffic_stats.service_id
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
WHERE projects.org_id = +sqlc.arg(org_id) AND traffic_stats.res = 3600 AND traffic_stats.at >= +sqlc.arg(since_at)
GROUP BY environments.project_id, services.environment_id, traffic_stats.at;
