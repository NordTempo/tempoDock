-- Each point of a service's use says which server it ran on, so what a
-- server hosted at a time is known after its environments moved: 0 is
-- unknown, -1 a 10-minute point its service changed servers in. Points
-- from before this get the server their service is on now.
ALTER TABLE service_stats ADD COLUMN server_id INTEGER NOT NULL DEFAULT 0;
UPDATE service_stats SET server_id = coalesce((
    SELECT e.server_id FROM services s JOIN environments e ON e.id = s.environment_id WHERE s.id = service_stats.service_id
), 0) WHERE res = 600 OR (res = 60 AND at >= unixepoch() - 3600);
