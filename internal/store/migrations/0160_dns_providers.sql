-- DNS connections besides Cloudflare (ADR 2026-12-16-dns-providers):
-- Hetzner, Route 53, DigitalOcean, OVH and Porkbun. Like
-- cloudflare_connections, the platform's (org_id NULL, maybe shared) or
-- an org's own; credentials are sealed JSON.
CREATE TABLE dns_connections (
    id            INTEGER PRIMARY KEY,
    org_id        INTEGER REFERENCES orgs (id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    provider      TEXT NOT NULL CHECK (provider IN ('hetzner', 'route53', 'digitalocean', 'ovh', 'porkbun')),
    shared        BOOLEAN NOT NULL DEFAULT 0,
    credentials   BLOB NOT NULL,
    status        TEXT NOT NULL DEFAULT 'ok' CHECK (status IN ('ok', 'invalid')),
    status_reason TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMP NOT NULL,
    updated_at    TIMESTAMP NOT NULL,
    updated_by    TEXT NOT NULL
);
CREATE UNIQUE INDEX dns_connections_name ON dns_connections (coalesce(org_id, 0), name);

CREATE TABLE dns_zones (
    id            INTEGER PRIMARY KEY,
    connection_id INTEGER NOT NULL REFERENCES dns_connections (id) ON DELETE CASCADE,
    zone_id       TEXT NOT NULL,
    name          TEXT NOT NULL,
    UNIQUE (connection_id, name)
);

-- The A/AAAA records of domains added from a provider's zone, a queue as
-- cloudflare_records is: want is what Dock wants, status how far the
-- provider is, gen guards the worker's result. added holds the values
-- Dock added ("A 192.0.2.1", one per line): Dock removes only those.
CREATE TABLE dns_records (
    id            INTEGER PRIMARY KEY,
    hostname      TEXT NOT NULL UNIQUE,
    domain_id     INTEGER REFERENCES domains (id) ON DELETE SET NULL,
    connection_id INTEGER NOT NULL REFERENCES dns_connections (id) ON DELETE CASCADE,
    zone_id       TEXT NOT NULL,
    zone_name     TEXT NOT NULL,
    added         TEXT NOT NULL DEFAULT '',
    want          TEXT NOT NULL DEFAULT 'present' CHECK (want IN ('present', 'absent')),
    status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ok', 'error')),
    reason        TEXT NOT NULL DEFAULT '',
    attempts      INTEGER NOT NULL DEFAULT 0,
    retry_at      TIMESTAMP,
    gen           INTEGER NOT NULL DEFAULT 0,
    updated_at    TIMESTAMP NOT NULL
);
CREATE INDEX dns_records_due ON dns_records (status, retry_at);
CREATE INDEX dns_records_domain ON dns_records (domain_id);
CREATE INDEX dns_records_connection ON dns_records (connection_id);
