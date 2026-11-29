-- name: ListPlatformDataPolicy :many
-- The platform's data access default from before ADR 0115, read only
-- when an org's policy turns into grants (a few rows).
SELECT * FROM platform_data_policy ORDER BY rule, subject, kind;

-- name: GetOrgSiteDefaults :one
SELECT * FROM org_site_defaults WHERE org_id = +?;

-- name: SetOrgSiteDefaults :exec
INSERT INTO org_site_defaults (org_id, settings, updated_by, updated_at) VALUES (?, ?, ?, ?)
ON CONFLICT (org_id) DO UPDATE SET settings = excluded.settings, updated_by = excluded.updated_by, updated_at = excluded.updated_at;

-- name: DeleteOrgSiteDefaults :exec
DELETE FROM org_site_defaults WHERE org_id = +?;
