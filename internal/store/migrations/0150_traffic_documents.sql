-- Pages browsers loaded (ADR 0119): GETs answered 2xx that the browser
-- fetched as a document, bots' left out, from the traffic counter. A
-- site's page loads from its script are set against them, for the
-- visitors the script missed.
ALTER TABLE traffic_stats ADD COLUMN documents INTEGER NOT NULL DEFAULT 0;
