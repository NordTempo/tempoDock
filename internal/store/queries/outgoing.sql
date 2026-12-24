-- AddOutgoing adds to a host's point: the five minutes or the hour so far.
-- name: AddOutgoing :exec
INSERT INTO outgoing_stats (service_id, res, at, host, requests, refused, failed, duration_ms,
    lat0, lat1, lat2, lat3, lat4, lat5, lat6, lat7, lat8, lat9)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (service_id, res, at, host) DO UPDATE SET
    requests = requests + excluded.requests, refused = refused + excluded.refused, failed = failed + excluded.failed,
    duration_ms = duration_ms + excluded.duration_ms,
    lat0 = lat0 + excluded.lat0, lat1 = lat1 + excluded.lat1, lat2 = lat2 + excluded.lat2, lat3 = lat3 + excluded.lat3,
    lat4 = lat4 + excluded.lat4, lat5 = lat5 + excluded.lat5, lat6 = lat6 + excluded.lat6, lat7 = lat7 + excluded.lat7,
    lat8 = lat8 + excluded.lat8, lat9 = lat9 + excluded.lat9;

-- name: AddOutgoingAnswer :exec
INSERT INTO outgoing_answers (service_id, at, host, status, requests) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (service_id, at, host, status) DO UPDATE SET requests = requests + excluded.requests;

-- name: AddOutgoingPath :exec
INSERT INTO outgoing_paths (service_id, at, host, method, path, requests, refused) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (service_id, at, host, method, path) DO UPDATE SET requests = requests + excluded.requests, refused = refused + excluded.refused;

-- SetOutgoingTraced notes that a service sent traces in an hour. After a
-- week without any, since starts over.
-- name: SetOutgoingTraced :exec
INSERT INTO outgoing_traced (service_id, since, at) VALUES (+sqlc.arg(service_id), +sqlc.arg(at), +sqlc.arg(at))
ON CONFLICT (service_id) DO UPDATE SET
    since = CASE WHEN excluded.at - at > 7 * 86400 THEN excluded.at ELSE since END,
    at = excluded.at;

-- name: GetOutgoingTraced :one
SELECT * FROM outgoing_traced WHERE service_id = +?;

-- ListOutgoingHosts is the hosts each service has by name in an hour, for
-- the cap a restarted daemon goes on counting to.
-- name: ListOutgoingHosts :many
SELECT service_id, host FROM outgoing_stats WHERE res = 3600 AND at = +sqlc.arg(hour) AND host <> '';

-- name: ListOutgoingPaths :many
SELECT service_id, host, method, path FROM outgoing_paths WHERE at = +sqlc.arg(hour);

-- name: ListOutgoingAnswers :many
SELECT service_id, host, status FROM outgoing_answers WHERE at = +sqlc.arg(hour);

-- name: PruneOutgoingStats :exec
DELETE FROM outgoing_stats WHERE res = +? AND at < +?;

-- name: PruneOutgoingAnswers :exec
DELETE FROM outgoing_answers WHERE at < +?;

-- name: PruneOutgoingPaths :exec
DELETE FROM outgoing_paths WHERE at < +?;

-- OutgoingPoints adds up a service's points in a range of time, of one
-- host or with '' of all.
-- name: OutgoingPoints :many
SELECT at, CAST(sum(requests) AS INTEGER) AS requests, CAST(sum(refused) AS INTEGER) AS refused, CAST(sum(failed) AS INTEGER) AS failed,
       CAST(sum(duration_ms) AS INTEGER) AS duration_ms,
       CAST(sum(lat0) AS INTEGER) AS lat0, CAST(sum(lat1) AS INTEGER) AS lat1, CAST(sum(lat2) AS INTEGER) AS lat2, CAST(sum(lat3) AS INTEGER) AS lat3, CAST(sum(lat4) AS INTEGER) AS lat4,
       CAST(sum(lat5) AS INTEGER) AS lat5, CAST(sum(lat6) AS INTEGER) AS lat6, CAST(sum(lat7) AS INTEGER) AS lat7, CAST(sum(lat8) AS INTEGER) AS lat8, CAST(sum(lat9) AS INTEGER) AS lat9
FROM outgoing_stats
WHERE service_id = +sqlc.arg(service_id) AND res = +sqlc.arg(res) AND at >= +sqlc.arg(since) AND (CAST(sqlc.arg(host) AS TEXT) = '' OR host = CAST(sqlc.arg(host) AS TEXT))
GROUP BY at ORDER BY at;

-- TopOutgoingHosts is the hosts by name a service asked most in a range of
-- time, and the most requests one point has; with a host, that one.
-- name: TopOutgoingHosts :many
SELECT host, CAST(sum(requests) AS INTEGER) AS requests, CAST(sum(refused) AS INTEGER) AS refused, CAST(sum(failed) AS INTEGER) AS failed,
       CAST(sum(duration_ms) AS INTEGER) AS duration_ms,
       CAST(sum(lat0) AS INTEGER) AS lat0, CAST(sum(lat1) AS INTEGER) AS lat1, CAST(sum(lat2) AS INTEGER) AS lat2, CAST(sum(lat3) AS INTEGER) AS lat3, CAST(sum(lat4) AS INTEGER) AS lat4,
       CAST(sum(lat5) AS INTEGER) AS lat5, CAST(sum(lat6) AS INTEGER) AS lat6, CAST(sum(lat7) AS INTEGER) AS lat7, CAST(sum(lat8) AS INTEGER) AS lat8, CAST(sum(lat9) AS INTEGER) AS lat9,
       CAST(max(requests) AS INTEGER) AS peak
FROM outgoing_stats
WHERE service_id = +sqlc.arg(service_id) AND res = +sqlc.arg(res) AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
  AND host <> '' AND (CAST(sqlc.arg(host) AS TEXT) = '' OR host = CAST(sqlc.arg(host) AS TEXT))
GROUP BY host ORDER BY 2 DESC, host LIMIT +sqlc.arg(lim);

-- OutgoingLines adds up hosts' requests in cells of a range of time.
-- name: OutgoingLines :many
SELECT host, CAST((at - +sqlc.arg(since)) / +sqlc.arg(cell) AS INTEGER) AS cell,
       CAST(sum(requests) AS INTEGER) AS requests, CAST(sum(refused) AS INTEGER) AS refused
FROM outgoing_stats
WHERE service_id = +sqlc.arg(service_id) AND res = +sqlc.arg(res) AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
  AND host IN (sqlc.slice(hosts))
GROUP BY host, 2;

-- OutgoingFirstSeen is the first hour kept each of these hosts was called
-- in.
-- name: OutgoingFirstSeen :many
SELECT host, CAST(min(at) AS INTEGER) AS first_seen FROM outgoing_stats
WHERE service_id = +sqlc.arg(service_id) AND res = 3600 AND host IN (sqlc.slice(hosts)) GROUP BY host;

-- OutgoingAnswers is what a host answered in a range of hours, most first.
-- name: OutgoingAnswers :many
SELECT status, CAST(sum(requests) AS INTEGER) AS requests FROM outgoing_answers
WHERE service_id = +sqlc.arg(service_id) AND host = +sqlc.arg(host) AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
GROUP BY status ORDER BY 2 DESC, status;

-- TopOutgoingPaths is a host's most requested paths in a range of hours.
-- name: TopOutgoingPaths :many
SELECT method, path, CAST(sum(requests) AS INTEGER) AS requests, CAST(sum(refused) AS INTEGER) AS refused FROM outgoing_paths
WHERE service_id = +sqlc.arg(service_id) AND host = +sqlc.arg(host) AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
GROUP BY method, path ORDER BY 3 DESC, path, method LIMIT +sqlc.arg(lim);

-- RecentOutgoing adds up every service's requests by host from since to
-- until, and those from lately on by themselves.
-- name: RecentOutgoing :many
SELECT service_id, host, CAST(sum(requests) AS INTEGER) AS requests,
       CAST(sum(CASE WHEN at >= +sqlc.arg(lately) THEN requests ELSE 0 END) AS INTEGER) AS lately,
       CAST(sum(CASE WHEN at >= +sqlc.arg(lately) THEN refused ELSE 0 END) AS INTEGER) AS lately_refused
FROM outgoing_stats WHERE res = 300 AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
GROUP BY service_id, host ORDER BY service_id;

-- UsualOutgoing is the most requests a service made to each host in one
-- hour of a range.
-- name: UsualOutgoing :many
SELECT host, CAST(max(requests) AS INTEGER) AS most FROM outgoing_stats
WHERE service_id = +sqlc.arg(service_id) AND res = 3600 AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
GROUP BY host;

-- UsualOutgoingTotal is UsualOutgoing for all hosts together.
-- name: UsualOutgoingTotal :one
SELECT CAST(coalesce(max(hours.requests), 0) AS INTEGER) AS most FROM (
    SELECT sum(requests) AS requests FROM outgoing_stats
    WHERE service_id = +sqlc.arg(service_id) AND res = 3600 AND at >= +sqlc.arg(since) AND at < +sqlc.arg(until)
    GROUP BY at
) AS hours;
