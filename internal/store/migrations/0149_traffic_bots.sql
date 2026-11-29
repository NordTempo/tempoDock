-- Bots at the proxy (ADR 0116): each known bot's requests to a service's
-- domains per hour, from the traffic counter (internal/node/traffic) the
-- minute tick drains. bot is internal/analytics/bots' ID. Kept as long as
-- the hour points (trafficKeepHours). Reads are per service and range.
CREATE TABLE traffic_bots (
    service_id INTEGER NOT NULL,
    at         INTEGER NOT NULL,
    bot        TEXT NOT NULL,
    requests   INTEGER NOT NULL,
    bytes      INTEGER NOT NULL,
    PRIMARY KEY (service_id, at, bot)
) WITHOUT ROWID;
CREATE INDEX traffic_bots_at ON traffic_bots (at);
