-- Paths of a domain that go to another service than the domain's own
-- (ADR 2026-12-23-paths-on-a-domain): the path with everything under it,
-- as node.NormalizePath writes it, the longest that fits first. They go
-- with their domain and with the service they lead to.
CREATE TABLE domain_paths (
    id           INTEGER PRIMARY KEY,
    domain_id    INTEGER NOT NULL REFERENCES domains (id) ON DELETE CASCADE,
    path         TEXT NOT NULL,
    service_id   INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    -- The service gets the URL without the path in front.
    strip_prefix BOOLEAN NOT NULL DEFAULT 0,
    created_at   TIMESTAMP NOT NULL,
    UNIQUE (domain_id, path)
);
CREATE INDEX domain_paths_service ON domain_paths (service_id);
