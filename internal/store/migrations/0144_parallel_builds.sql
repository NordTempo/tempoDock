-- How many builds a builder runs at once (ADR 0089 amendment
-- 2026-11-28): set in Dock, not in the server's config file, and sent
-- to the server over the node link. They share its BuildKit caps.
ALTER TABLE servers ADD COLUMN parallel_builds INTEGER NOT NULL DEFAULT 1;
