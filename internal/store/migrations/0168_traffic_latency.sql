-- How long a service's requests took, per minute and hour, for its p95
-- over time: lat0 to lat9 as in traffic_paths (migration 98). Hours kept
-- so far get theirs from their paths; minutes start empty.
ALTER TABLE traffic_stats ADD COLUMN lat0 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat1 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat2 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat3 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat4 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat5 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat6 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat7 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat8 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_stats ADD COLUMN lat9 INTEGER NOT NULL DEFAULT 0;
UPDATE traffic_stats SET (lat0, lat1, lat2, lat3, lat4, lat5, lat6, lat7, lat8, lat9) = (
    SELECT coalesce(sum(p.lat0), 0), coalesce(sum(p.lat1), 0), coalesce(sum(p.lat2), 0), coalesce(sum(p.lat3), 0),
           coalesce(sum(p.lat4), 0), coalesce(sum(p.lat5), 0), coalesce(sum(p.lat6), 0), coalesce(sum(p.lat7), 0),
           coalesce(sum(p.lat8), 0), coalesce(sum(p.lat9), 0)
    FROM traffic_paths AS p WHERE p.service_id = traffic_stats.service_id AND p.at = traffic_stats.at
) WHERE res = 3600;
