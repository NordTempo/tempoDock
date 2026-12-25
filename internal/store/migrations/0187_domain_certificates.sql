-- The certificate Dock obtained over ACME DNS-01 for one domain a CA
-- can't visit (a private address), and where getting or renewing it is.
-- It goes with its domain, so nobody who claims the name later gets it.
CREATE TABLE domain_certificates (
    domain_id  INTEGER PRIMARY KEY REFERENCES domains (id) ON DELETE CASCADE,
    chain      TEXT NOT NULL DEFAULT '',
    key        BLOB NOT NULL DEFAULT x'',
    not_before TIMESTAMP,
    not_after  TIMESTAMP,
    error      TEXT NOT NULL DEFAULT '',
    attempts   INTEGER NOT NULL DEFAULT 0,
    retry_at   TIMESTAMP,
    updated_at TIMESTAMP NOT NULL
);
