-- Projects may only create environments their organization has defined, so
-- the names in use that were made without defining them are defined now.
INSERT OR IGNORE INTO org_environments (org_id, name)
SELECT projects.org_id, environments.name
FROM environments JOIN projects ON projects.id = environments.project_id
WHERE environments.archived_at IS NULL AND projects.archived_at IS NULL AND environments.preview = 0;
