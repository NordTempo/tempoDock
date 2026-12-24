-- SaveDomainPath sends a path of a domain to a service, in place of the
-- one it went to.
-- name: SaveDomainPath :exec
INSERT INTO domain_paths (domain_id, path, service_id, strip_prefix, created_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (domain_id, path) DO UPDATE SET service_id = excluded.service_id, strip_prefix = excluded.strip_prefix;

-- name: DeleteDomainPath :execrows
DELETE FROM domain_paths WHERE domain_id = +? AND path = +? AND service_id = +?;

-- ServiceIsRouted says whether requests reach a service: by a domain or a
-- path it has, or by one that is staged and comes with its first release.
-- name: ServiceIsRouted :one
SELECT CAST(EXISTS (SELECT 1 FROM domains WHERE domains.service_id = +sqlc.arg(service_id))
    OR EXISTS (SELECT 1 FROM domain_paths WHERE domain_paths.service_id = +sqlc.arg(service_id))
    OR EXISTS (SELECT 1 FROM staged_domains WHERE staged_domains.service_id = +sqlc.arg(service_id) AND staged_domains.action = 'add' AND staged_domains.redirect_to = '') AS BOOLEAN);

-- ListProjectDomainPaths returns the paths of a project's domains and
-- those that lead to its services, with who can open them: the path's
-- service's access, or the domain's service's when that has none.
-- name: ListProjectDomainPaths :many
SELECT domains.hostname, domains.status AS domain_status, domains.service_id AS domain_service_id, owners.name AS domain_service_name,
       owners.environment_id AS domain_environment_id, homes.name AS domain_environment_name, homes.project_id AS domain_project_id, home_projects.name AS domain_project_name,
       domain_paths.path, domain_paths.strip_prefix, domain_paths.created_at,
       services.id AS service_id, services.name AS service_name, services.environment_id, environments.name AS environment_name, environments.project_id, projects.name AS project_name, projects.org_id,
       CAST(coalesce(service_access.mode, domain_access.mode, 'public') AS TEXT) AS access_mode,
       CAST(services.stopped_at IS NULL AND services.archived_at IS NULL AND coalesce(active.host_port, 0) > 0 AS BOOLEAN) AS running
FROM domain_paths
JOIN domains ON domains.id = domain_paths.domain_id
JOIN services AS owners ON owners.id = domains.service_id
JOIN environments AS homes ON homes.id = owners.environment_id
JOIN projects AS home_projects ON home_projects.id = homes.project_id
JOIN services ON services.id = domain_paths.service_id
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
LEFT JOIN service_access ON service_access.service_id = services.id
LEFT JOIN service_access AS domain_access ON domain_access.service_id = owners.id
LEFT JOIN releases AS active ON active.service_id = services.id AND active.status = 'active'
WHERE homes.project_id = +sqlc.arg(project_id) OR environments.project_id = +sqlc.arg(project_id)
ORDER BY domains.id, domain_paths.path;

-- GetPathOfHostname returns the service that gets a path of a hostname,
-- of its verified claim.
-- name: GetPathOfHostname :one
SELECT domain_paths.service_id FROM domain_paths
JOIN domains ON domains.id = domain_paths.domain_id
WHERE domains.hostname = +sqlc.arg(hostname) AND domains.verified_at IS NOT NULL AND domain_paths.path = +sqlc.arg(path);

-- ListRoutablePaths returns the paths of the domains one server routes
-- (ListRoutableDomains and ListForwardedDomains, whose columns these are,
-- for the service the path leads to). Its host port is the one that
-- reaches it on that server: its release's, or that of its forward when
-- it moved away; 0 when nothing there does. Archived counts as stopped.
-- name: ListRoutablePaths :many
SELECT domains.hostname, domain_paths.path, domain_paths.strip_prefix, domain_paths.service_id,
       services.name AS service_name,
       CAST(services.stopped_at IS NOT NULL OR services.archived_at IS NOT NULL AS BOOLEAN) AS stopped,
       environments.id AS environment_id, environments.project_id, projects.org_id,
       CAST(environments.asleep_at IS NOT NULL AS BOOLEAN) AS asleep,
       CAST(environments.sleep_after_minutes > 0 OR environments.asleep_at IS NOT NULL AS BOOLEAN) AS sleepable,
       CAST(environments.server_id != +sqlc.arg(server_id) AS BOOLEAN) AS forwarded,
       CAST(coalesce(CASE WHEN environments.server_id = +sqlc.arg(server_id) THEN active.host_port ELSE server_forwards.host_port END, 0) AS INTEGER) AS host_port,
       CAST(coalesce(active.id, 0) AS INTEGER) AS release_id,
       CAST(coalesce(active.security_headers, 0) AS BOOLEAN) AS security_headers,
       CAST(coalesce(service_access.mode, '') AS TEXT) AS access_mode,
       CAST(coalesce(service_access.username, '') AS TEXT) AS access_username,
       CAST(coalesce(service_access.password_hash, '') AS TEXT) AS access_password_hash,
       service_access.key AS access_key
FROM domain_paths
JOIN domains ON domains.id = domain_paths.domain_id
JOIN services AS owners ON owners.id = domains.service_id
JOIN environments AS homes ON homes.id = owners.environment_id
JOIN services ON services.id = domain_paths.service_id
JOIN environments ON environments.id = services.environment_id
JOIN projects ON projects.id = environments.project_id
LEFT JOIN server_forwards ON server_forwards.service_id = services.id AND server_forwards.server_id = +sqlc.arg(server_id)
LEFT JOIN releases AS active ON active.service_id = services.id AND active.status = 'active'
LEFT JOIN service_access ON service_access.service_id = services.id
WHERE domains.verified_at IS NOT NULL
  AND (homes.server_id = +sqlc.arg(server_id) OR domains.service_id IN (SELECT f.service_id FROM server_forwards AS f WHERE f.server_id = +sqlc.arg(server_id)))
ORDER BY domain_paths.service_id, domain_paths.id;
