-- Certificates for one domain each (hostcerts).

-- name: ListDomainCertificates :many
-- Every verified domain that wants one, or has tried. One at a private
-- address of its server wants one while nothing else serves it, and from
-- then on to renew it. The fewest failed attempts come first, so one that
-- keeps failing holds up nobody.
SELECT domains.id AS domain_id, domains.hostname, projects.org_id,
       CAST(domains.private AND (coalesce(domain_certificates.chain, '') != '' OR domains.status IN ('issuing_certificate', 'error')) AS BOOLEAN) AS wanted,
       CAST(services.archived_at IS NOT NULL AS BOOLEAN) AS archived,
       projects.id AS project_id, projects.name AS project, environments.name AS environment,
       services.id AS service_id, services.name AS service, environments.server_id,
       CAST(coalesce(domain_certificates.chain, '') AS TEXT) AS chain, domain_certificates.key,
       domain_certificates.not_before, domain_certificates.not_after,
       CAST(coalesce(domain_certificates.error, '') AS TEXT) AS error,
       CAST(coalesce(domain_certificates.attempts, 0) AS INTEGER) AS attempts,
       domain_certificates.retry_at,
       CAST(domain_certificates.domain_id IS NOT NULL AS BOOLEAN) AS tried
FROM domains
JOIN services ON services.id = domains.service_id
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
LEFT JOIN domain_certificates ON domain_certificates.domain_id = domains.id
WHERE domains.verified_at IS NOT NULL
  AND (domains.private AND domains.status IN ('issuing_certificate', 'error') OR domain_certificates.domain_id IS NOT NULL)
ORDER BY attempts, domains.id;

-- name: GetDomainCertificateError :one
-- Why the last attempt failed; '' after one that didn't.
SELECT error FROM domain_certificates WHERE domain_id = +?;

-- name: SaveDomainCertificate :execrows
-- A successful issuance: the chain and sealed key, and no error. No row
-- when the domain went meanwhile, also if another has its ID now.
INSERT INTO domain_certificates (domain_id, chain, key, not_before, not_after, error, attempts, retry_at, updated_at)
SELECT domains.id, CAST(sqlc.arg(chain) AS TEXT), CAST(sqlc.arg(key) AS BLOB), sqlc.arg(not_before), sqlc.arg(not_after), '', 0, NULL, sqlc.arg(updated_at)
FROM domains WHERE domains.id = +sqlc.arg(domain_id) AND domains.service_id = +sqlc.arg(service_id) AND domains.hostname = sqlc.arg(hostname) AND domains.verified_at IS NOT NULL
ON CONFLICT (domain_id) DO UPDATE SET
    chain = excluded.chain, key = excluded.key, not_before = excluded.not_before, not_after = excluded.not_after,
    error = '', attempts = 0, retry_at = NULL, updated_at = excluded.updated_at;

-- name: FailDomainCertificate :execrows
-- A failed attempt: its error, the failures so far and the next try (NULL
-- waits for a change), keeping a certificate issued before. No row when
-- the domain went meanwhile.
INSERT INTO domain_certificates (domain_id, error, attempts, retry_at, updated_at)
SELECT domains.id, CAST(sqlc.arg(error) AS TEXT), CAST(sqlc.arg(attempts) AS INTEGER), sqlc.narg(retry_at), sqlc.arg(updated_at)
FROM domains WHERE domains.id = +sqlc.arg(domain_id) AND domains.service_id = +sqlc.arg(service_id) AND domains.hostname = sqlc.arg(hostname) AND domains.verified_at IS NOT NULL
ON CONFLICT (domain_id) DO UPDATE SET
    error = excluded.error, attempts = excluded.attempts, retry_at = excluded.retry_at, updated_at = excluded.updated_at;

-- name: DeleteDomainCertificate :exec
-- A domain that needs none any more.
DELETE FROM domain_certificates WHERE domain_id = +?;

-- name: RetryWaitingDomainCertificates :exec
-- Something changed: the failures that waited for it try again now.
UPDATE domain_certificates SET retry_at = ? WHERE error != '' AND retry_at IS NULL;

-- name: RetryFailedDomainCertificates :execrows
-- `dock dns retry`: every failure tries again now.
UPDATE domain_certificates SET retry_at = ? WHERE error != '';
