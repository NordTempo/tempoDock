-- Crawler rules (ADR 0123): each bot's requests that Dock's proxy refused
-- (403) and slowed (429) by its site's rules, among requests.
ALTER TABLE traffic_bots ADD COLUMN refused INTEGER NOT NULL DEFAULT 0;
ALTER TABLE traffic_bots ADD COLUMN slowed INTEGER NOT NULL DEFAULT 0;
