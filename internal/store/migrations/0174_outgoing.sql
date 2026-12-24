-- The requests a service makes to other sites (ADR
-- 2026-12-23-outgoing-requests), counted on its server from the client
-- spans it sends and drained by the minute tick. Timestamps are unix
-- seconds. res is 300 (kept 24 hours) or 3600 (kept 30 days). At most 200
-- hosts are kept by name per service and hour; host '' is the rest
-- together. lat0 to lat9 as in traffic_paths.
CREATE TABLE outgoing_stats (
    service_id  INTEGER NOT NULL,
    res         INTEGER NOT NULL,
    at          INTEGER NOT NULL,
    host        TEXT NOT NULL,
    requests    INTEGER NOT NULL,
    -- Answered 403 or 429, and answered 5xx or not at all.
    refused     INTEGER NOT NULL,
    failed      INTEGER NOT NULL,
    duration_ms INTEGER NOT NULL,
    lat0        INTEGER NOT NULL,
    lat1        INTEGER NOT NULL,
    lat2        INTEGER NOT NULL,
    lat3        INTEGER NOT NULL,
    lat4        INTEGER NOT NULL,
    lat5        INTEGER NOT NULL,
    lat6        INTEGER NOT NULL,
    lat7        INTEGER NOT NULL,
    lat8        INTEGER NOT NULL,
    lat9        INTEGER NOT NULL,
    PRIMARY KEY (service_id, res, at, host)
) WITHOUT ROWID;
CREATE INDEX outgoing_stats_prune ON outgoing_stats (res, at);

-- What a host answered, per hour: HTTP statuses, 0 for no answer. Kept 30
-- days.
CREATE TABLE outgoing_answers (
    service_id INTEGER NOT NULL,
    at         INTEGER NOT NULL,
    host       TEXT NOT NULL,
    status     INTEGER NOT NULL,
    requests   INTEGER NOT NULL,
    PRIMARY KEY (service_id, at, host, status)
) WITHOUT ROWID;
CREATE INDEX outgoing_answers_at ON outgoing_answers (at);

-- Requests per host, method and path (IDs replaced by ":id"), per hour.
-- Kept 30 days.
CREATE TABLE outgoing_paths (
    service_id INTEGER NOT NULL,
    at         INTEGER NOT NULL,
    host       TEXT NOT NULL,
    method     TEXT NOT NULL,
    path       TEXT NOT NULL,
    requests   INTEGER NOT NULL,
    refused    INTEGER NOT NULL,
    PRIMARY KEY (service_id, at, host, method, path)
) WITHOUT ROWID;
CREATE INDEX outgoing_paths_at ON outgoing_paths (at);

-- The services that send traces, since when, and the last hour they did:
-- a service without a row calls other sites unseen.
CREATE TABLE outgoing_traced (
    service_id INTEGER PRIMARY KEY,
    since      INTEGER NOT NULL,
    at         INTEGER NOT NULL
);
