-- name: ListDNSConnectionsOf :many
-- An org's DNS connections (org 0: the platform's), by name.
SELECT * FROM dns_connections WHERE coalesce(org_id, 0) = +CAST(sqlc.arg(org) AS INTEGER) ORDER BY name;

-- name: GetDNSConnection :one
-- An org's DNS connection (org 0: the platform's) by name.
SELECT * FROM dns_connections WHERE coalesce(org_id, 0) = +CAST(sqlc.arg(org) AS INTEGER) AND name = +sqlc.arg(name);

-- name: GetDNSConnectionByID :one
SELECT * FROM dns_connections WHERE id = +?;

-- name: CreateDNSConnection :one
INSERT INTO dns_connections (org_id, name, provider, shared, credentials, created_at, updated_at, updated_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateDNSConnection :exec
-- New credentials (checked): the connection works again.
UPDATE dns_connections SET credentials = ?, status = 'ok', status_reason = '', updated_at = ?, updated_by = ?
WHERE id = +?;

-- name: SetDNSConnectionShared :exec
UPDATE dns_connections SET shared = ?, updated_at = ?, updated_by = ? WHERE id = +?;

-- name: SetDNSConnectionStatus :exec
UPDATE dns_connections SET status = ?, status_reason = ? WHERE id = +?;

-- name: DeleteDNSConnection :exec
DELETE FROM dns_connections WHERE id = +?;

-- name: ListDNSZones :many
-- Every DNS connection's zones with whose they are (org 0: the
-- platform's), whether orgs may use them, and the connection's name and
-- provider; few, kept in memory to match hostnames.
SELECT sqlc.embed(dns_zones), CAST(coalesce(dns_connections.org_id, 0) AS INTEGER) AS org_id, dns_connections.shared,
    dns_connections.name AS connection_name, dns_connections.provider
FROM dns_zones JOIN dns_connections ON dns_connections.id = dns_zones.connection_id
ORDER BY dns_zones.name, dns_zones.connection_id;

-- name: DeleteDNSZones :exec
DELETE FROM dns_zones WHERE connection_id = +?;

-- name: SaveDNSZone :exec
INSERT INTO dns_zones (connection_id, zone_id, name) VALUES (?, ?, ?);

-- name: SaveDNSRecord :execrows
-- Gives a domain's hostname its records through a connection, pending.
-- A row being deleted (absent, or its domain gone) comes back for the
-- domain, keeping what Dock added through the same connection; a live
-- domain's row is never taken over.
INSERT INTO dns_records (hostname, domain_id, connection_id, zone_id, zone_name, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (hostname) DO UPDATE SET
    domain_id = excluded.domain_id, connection_id = excluded.connection_id, zone_id = excluded.zone_id, zone_name = excluded.zone_name,
    added = CASE WHEN dns_records.connection_id = excluded.connection_id THEN dns_records.added ELSE '' END,
    want = 'present', status = 'pending', reason = '',
    attempts = 0, retry_at = NULL, gen = dns_records.gen + 1, updated_at = excluded.updated_at
WHERE dns_records.want = 'absent' OR dns_records.domain_id IS NULL;

-- name: GetDNSRecord :one
SELECT * FROM dns_records WHERE hostname = +?;

-- name: ListServiceDNSRecords :many
-- The records of a service's domains, for its domain list.
SELECT * FROM dns_records WHERE domain_id IN (SELECT id FROM domains WHERE service_id = +?);

-- name: ListDueDNSRecords :many
-- Pending records whose connection works and whose retry is due, with
-- the address of the server their domain is on (none once the domain is
-- gone).
SELECT sqlc.embed(dns_records), CAST(coalesce(environments.server_id, 0) AS INTEGER) AS server_id
FROM dns_records
JOIN dns_connections ON dns_connections.id = dns_records.connection_id
LEFT JOIN domains ON domains.id = dns_records.domain_id
LEFT JOIN services ON services.id = domains.service_id
LEFT JOIN environments ON environments.id = services.environment_id
WHERE dns_records.status = 'pending' AND dns_connections.status = 'ok'
  AND (dns_records.retry_at IS NULL OR dns_records.retry_at <= +sqlc.arg(now))
ORDER BY dns_records.id
LIMIT +sqlc.arg(max);

-- name: NextDNSRecordRetry :many
-- The earliest held-back retry of a pending record whose connection works.
SELECT dns_records.retry_at FROM dns_records
JOIN dns_connections ON dns_connections.id = dns_records.connection_id
WHERE dns_records.status = 'pending' AND dns_connections.status = 'ok' AND dns_records.retry_at IS NOT NULL
ORDER BY dns_records.retry_at LIMIT 1;

-- name: UpdateDNSRecord :execrows
-- What the worker did, saved only if nothing else changed the row since
-- it loaded generation gen.
UPDATE dns_records
SET added = ?, status = ?, reason = ?, attempts = ?, retry_at = ?, updated_at = ?
WHERE id = +sqlc.arg(id) AND gen = +sqlc.arg(gen);

-- name: SetDNSRecordAdded :exec
-- What Dock added for a hostname, kept even when the row changed since
-- the worker loaded it: the values are in the provider either way. A row
-- moved to another connection of the zone keeps them (its added is as
-- loaded); one taken over through another connection had them cleared.
UPDATE dns_records SET added = ?
WHERE id = +sqlc.arg(id) AND hostname = +sqlc.arg(hostname)
  AND (connection_id = +sqlc.arg(connection_id) OR added = +sqlc.arg(loaded));

-- name: DeleteDNSRecord :exec
-- A removed record's row, unless it was asked for again meanwhile.
DELETE FROM dns_records WHERE id = +sqlc.arg(id) AND gen = +sqlc.arg(gen);

-- name: SetDomainDNSRecordAbsent :exec
-- The domain goes: remove the values Dock added for it.
UPDATE dns_records SET want = 'absent', status = 'pending', reason = '', attempts = 0, retry_at = NULL, gen = gen + 1, updated_at = ?
WHERE domain_id = +?;

-- name: SetServiceDNSRecordsAbsent :exec
-- The service is archived: remove the values Dock added for its domains.
UPDATE dns_records SET want = 'absent', status = 'pending', reason = '', attempts = 0, retry_at = NULL, gen = gen + 1, updated_at = ?
WHERE domain_id IN (SELECT id FROM domains WHERE service_id = +?);

-- name: RetryServerDNSRecords :execrows
-- The records of the domains on a server, to be checked against its
-- addresses again: it reported others, or an environment moved to it.
UPDATE dns_records SET status = 'pending', reason = '', attempts = 0, retry_at = NULL, gen = gen + 1, updated_at = ?
WHERE want = 'present' AND domain_id IN (
    SELECT domains.id FROM domains
    JOIN services ON services.id = domains.service_id
    JOIN environments ON environments.id = services.environment_id
    WHERE environments.server_id = +sqlc.arg(server_id)
);

-- name: RetryConnectionDNSRecords :exec
-- A connection's failed records, after it got new credentials or was
-- refreshed.
UPDATE dns_records SET status = 'pending', reason = '', attempts = 0, retry_at = NULL, gen = gen + 1, updated_at = ?
WHERE connection_id = +? AND status = 'error';

-- name: RetryFailedDNSRecords :execrows
UPDATE dns_records SET status = 'pending', reason = '', attempts = 0, retry_at = NULL, gen = gen + 1, updated_at = ?
WHERE status = 'error';

-- name: ListConnectionDNSRecords :many
-- A connection's records with the org they serve (0 once the domain is
-- gone), for moving them when it loses a zone or goes.
SELECT sqlc.embed(dns_records), CAST(coalesce(projects.org_id, 0) AS INTEGER) AS org_id
FROM dns_records
LEFT JOIN domains ON domains.id = dns_records.domain_id
LEFT JOIN services ON services.id = domains.service_id
LEFT JOIN environments ON environments.id = services.environment_id
LEFT JOIN projects ON projects.id = environments.project_id
WHERE dns_records.connection_id = +?
ORDER BY dns_records.id;

-- name: MoveDNSRecord :exec
-- A record goes to another connection that holds its zone, to be worked
-- on there.
UPDATE dns_records
SET connection_id = ?, zone_id = ?, status = 'pending', reason = '', attempts = 0, retry_at = NULL, gen = gen + 1, updated_at = ?
WHERE id = +?;

-- name: FailDNSRecord :exec
-- A record no connection may work on: failed, saying what to do.
UPDATE dns_records
SET status = 'error', reason = ?, attempts = 0, retry_at = NULL, gen = gen + 1, updated_at = ?
WHERE id = +?;

-- name: CountConnectionDNSRecords :one
SELECT COUNT(*) FROM dns_records WHERE connection_id = +? AND want = 'present';

-- name: RetryEnvironmentDNSRecords :exec
-- The records of an environment's domains, after it moved to another
-- server: pointed at the new server's addresses.
UPDATE dns_records SET status = 'pending', reason = '', attempts = 0, retry_at = NULL, gen = gen + 1, updated_at = ?
WHERE want = 'present' AND domain_id IN (
    SELECT domains.id FROM domains
    JOIN services ON services.id = domains.service_id
    WHERE services.environment_id = +sqlc.arg(environment_id)
);
