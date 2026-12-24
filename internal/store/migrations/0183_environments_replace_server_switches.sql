-- Organizations say where each environment runs, so the switches on a
-- server and the placements by kind go (ADR 2026-12-24-servers-have-no-kinds).
-- Nothing may land on another server than it would have before.

-- Keeps a project's new environments of one name on a server, whatever
-- the organization's list says: pins, and projects that would otherwise
-- have gone somewhere new. An operator ends them.
CREATE TABLE project_environment_servers (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    server_id  INTEGER NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    -- 0: only while the server has room.
    pinned     BOOLEAN NOT NULL,
    PRIMARY KEY (project_id, name)
) WITHOUT ROWID;
CREATE INDEX project_environment_servers_server ON project_environment_servers (server_id);

-- What new environments of each name are: production by name, or because
-- the organization already runs production under it.
CREATE TABLE migrated_kinds (
    org_id INTEGER NOT NULL,
    name   TEXT NOT NULL,
    kind   TEXT NOT NULL,
    PRIMARY KEY (org_id, name)
) WITHOUT ROWID;
INSERT INTO migrated_kinds (org_id, name, kind)
SELECT oe.org_id, oe.name, CASE WHEN oe.name = 'production' OR (oe.name != 'previews' AND EXISTS (
    SELECT 1 FROM environments e JOIN projects p ON p.id = e.project_id
    WHERE p.org_id = oe.org_id AND e.name = oe.name AND e.kind = 'production'
      AND e.preview = 0 AND e.archived_at IS NULL AND p.archived_at IS NULL
)) THEN 'production' ELSE 'non_production' END
FROM org_environments oe;

-- A server closed to new placements stays open only to the organizations
-- that already have something there.
INSERT OR IGNORE INTO server_orgs (server_id, org_id)
SELECT s.id, p.org_id FROM servers s
JOIN environments e ON e.server_id = s.id JOIN projects p ON p.id = e.project_id
WHERE s.disabled_for_placement = 1 AND s.all_orgs = 1
UNION
SELECT s.id, p.org_id FROM servers s
JOIN project_placements pl ON pl.server_id = s.id JOIN projects p ON p.id = pl.project_id
WHERE s.disabled_for_placement = 1 AND s.all_orgs = 1;
UPDATE servers SET all_orgs = 0 WHERE disabled_for_placement = 1;
DELETE FROM server_orgs
WHERE server_id IN (SELECT id FROM servers WHERE disabled_for_placement = 1)
  AND NOT EXISTS (SELECT 1 FROM environments e JOIN projects p ON p.id = e.project_id
    WHERE e.server_id = server_orgs.server_id AND p.org_id = server_orgs.org_id)
  AND NOT EXISTS (SELECT 1 FROM project_placements pl JOIN projects p ON p.id = pl.project_id
    WHERE pl.server_id = server_orgs.server_id AND p.org_id = server_orgs.org_id);

-- Named servers that took nothing new of the environment leave its list.
DELETE FROM org_environment_servers WHERE NOT EXISTS (
    SELECT 1 FROM servers s JOIN migrated_kinds k ON k.org_id = org_environment_servers.org_id AND k.name = org_environment_servers.name
    WHERE s.id = org_environment_servers.server_id AND s.disabled_for_placement = 0
      AND CASE k.kind WHEN 'production' THEN s.accepts_production ELSE s.accepts_non_production END = 1
);

-- "Any server" becomes the servers that take the environment today.
INSERT INTO org_environment_servers (org_id, name, server_id)
SELECT oe.org_id, oe.name, s.id
FROM org_environments oe JOIN migrated_kinds k ON k.org_id = oe.org_id AND k.name = oe.name JOIN servers s
WHERE oe.any_server = 1 AND s.disabled_for_placement = 0
  AND CASE k.kind WHEN 'production' THEN s.accepts_production ELSE s.accepts_non_production END = 1
  AND (s.all_orgs = 1 OR EXISTS (SELECT 1 FROM server_orgs so WHERE so.server_id = s.id AND so.org_id = oe.org_id));

-- A pin held for every environment of its kind.
INSERT INTO project_environment_servers (project_id, name, server_id, pinned)
SELECT pl.project_id, k.name, pl.server_id, 1
FROM project_placements pl JOIN projects p ON p.id = pl.project_id
JOIN migrated_kinds k ON k.org_id = p.org_id AND k.kind = pl.kind
JOIN servers s ON s.id = pl.server_id
WHERE pl.pinned = 1 AND (s.all_orgs = 1 OR EXISTS (SELECT 1 FROM server_orgs so WHERE so.server_id = s.id AND so.org_id = p.org_id));

-- On "any server" a project's next environment followed the last one of
-- its kind. From a list it goes where the project runs that kind, or else
-- anything: when that isn't the same one server, the project keeps it.
INSERT INTO project_environment_servers (project_id, name, server_id, pinned)
SELECT pl.project_id, k.name, pl.server_id, 0
FROM project_placements pl JOIN projects p ON p.id = pl.project_id
JOIN migrated_kinds k ON k.org_id = p.org_id AND k.kind = pl.kind
JOIN org_environments oe ON oe.org_id = k.org_id AND oe.name = k.name AND oe.any_server = 1
JOIN servers s ON s.id = pl.server_id
WHERE pl.pinned = 0 AND (s.all_orgs = 1 OR EXISTS (SELECT 1 FROM server_orgs so WHERE so.server_id = s.id AND so.org_id = p.org_id))
  AND pl.server_id IS NOT (
    SELECT CASE WHEN count(*) = 1 THEN max(near.server_id) END FROM (
        SELECT l.server_id, rank() OVER (ORDER BY
            EXISTS (SELECT 1 FROM environments e WHERE e.project_id = pl.project_id AND e.server_id = l.server_id AND e.archived_at IS NULL AND e.kind = pl.kind) DESC,
            EXISTS (SELECT 1 FROM environments e WHERE e.project_id = pl.project_id AND e.server_id = l.server_id AND e.archived_at IS NULL) DESC
        ) AS place
        FROM org_environment_servers l WHERE l.org_id = oe.org_id AND l.name = oe.name
    ) AS near WHERE near.place = 1
  );

-- A new install has no server yet: its organization stays on any.
UPDATE org_environments SET any_server = 0 WHERE EXISTS (SELECT 1 FROM servers);

DROP TABLE migrated_kinds;
DROP TABLE project_placements;
ALTER TABLE servers DROP COLUMN accepts_production;
ALTER TABLE servers DROP COLUMN accepts_non_production;
ALTER TABLE servers DROP COLUMN disabled_for_placement;
ALTER TABLE join_tokens DROP COLUMN accepts_production;
ALTER TABLE join_tokens DROP COLUMN accepts_non_production;
