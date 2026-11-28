-- Builders set from Dock, not the server's config file (ADR 0113): the
-- BuildKit caps, the build timeout, whether previews build there, and an
-- optional limit to some orgs or projects.
--
-- build_from_file marks a server whose caps still come from its
-- [buildkit] section: the control plane copies them once (its own at
-- start, a node's from its hello), and from then on these columns win.
ALTER TABLE servers ADD COLUMN build_memory_mb INTEGER NOT NULL DEFAULT 2048;
ALTER TABLE servers ADD COLUMN build_cpus REAL NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN build_timeout_minutes INTEGER NOT NULL DEFAULT 30;
ALTER TABLE servers ADD COLUMN build_from_file BOOLEAN NOT NULL DEFAULT 1;
ALTER TABLE servers ADD COLUMN builds_previews BOOLEAN NOT NULL DEFAULT 1;
UPDATE servers SET builds_previews = builds_non_production;

-- A builder with rows here builds only for these orgs, or projects in
-- them (project_id set); without rows it builds for every org.
CREATE TABLE builder_scopes (
    server_id  INTEGER NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    org_id     INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    project_id INTEGER REFERENCES projects (id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX builder_scopes_unique ON builder_scopes (server_id, org_id, IFNULL(project_id, 0));
