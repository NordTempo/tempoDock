-- The environments an organization's projects can have and the servers new
-- ones are created on, and which organizations may use a server
-- (ADR 2026-12-23-environments-run-on-servers).
--
-- Every organization starts with production, previews (the previews of
-- pull requests) and the names its projects use, each on any server: what
-- the servers accept decides, as before, so nothing is placed differently.
CREATE TABLE org_environments (
    org_id     INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    -- Off: only the servers in org_environment_servers, which may be none.
    any_server BOOLEAN NOT NULL DEFAULT 1,
    PRIMARY KEY (org_id, name)
) WITHOUT ROWID;

CREATE TABLE org_environment_servers (
    org_id    INTEGER NOT NULL,
    name      TEXT NOT NULL,
    server_id INTEGER NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    PRIMARY KEY (org_id, name, server_id),
    FOREIGN KEY (org_id, name) REFERENCES org_environments (org_id, name) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE INDEX org_environment_servers_server ON org_environment_servers (server_id);

INSERT INTO org_environments (org_id, name)
SELECT orgs.id, fixed.name
FROM orgs, (SELECT 'production' AS name UNION ALL SELECT 'previews') AS fixed
UNION
SELECT projects.org_id, environments.name
FROM environments JOIN projects ON projects.id = environments.project_id
WHERE environments.archived_at IS NULL AND projects.archived_at IS NULL AND environments.preview = 0;

-- Every organization may use a server until an operator names the ones
-- that may (server_orgs). Off with no rows: none may.
ALTER TABLE servers ADD COLUMN all_orgs BOOLEAN NOT NULL DEFAULT 1;
CREATE TABLE server_orgs (
    server_id INTEGER NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    org_id    INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    PRIMARY KEY (server_id, org_id)
) WITHOUT ROWID;
CREATE INDEX server_orgs_org ON server_orgs (org_id);
