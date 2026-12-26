-- +goose Up
-- For a move of services to another project: the service's name before and
-- after, and the release that serves it there, NULL for one that doesn't run.
ALTER TABLE environment_move_services ADD COLUMN name TEXT NOT NULL DEFAULT '';
ALTER TABLE environment_move_services ADD COLUMN new_name TEXT NOT NULL DEFAULT '';
ALTER TABLE environment_move_services ADD COLUMN new_release_id INTEGER REFERENCES releases (id);
CREATE INDEX environment_move_services_new_release ON environment_move_services (new_release_id) WHERE new_release_id IS NOT NULL;
-- beside: it starts there next to the old one and never stops.
ALTER TABLE environment_move_services ADD COLUMN beside BOOLEAN NOT NULL DEFAULT 0;
