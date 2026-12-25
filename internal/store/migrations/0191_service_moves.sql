-- +goose Up
-- A move of services to another project's environment is a move of the
-- environment they leave with to_environment_id set: it holds both
-- environments, and only the services it names move. Both servers are the
-- one they stay on.
ALTER TABLE environment_moves ADD COLUMN to_environment_id INTEGER REFERENCES environments (id);
CREATE INDEX environment_moves_to_environment ON environment_moves (to_environment_id) WHERE to_environment_id IS NOT NULL;
-- Overviews ask for the moves that run or ended lately.
CREATE INDEX environment_moves_finished ON environment_moves (finished_at);

-- For those: the service's name before and after, and the release that
-- serves it there, NULL for one that doesn't run.
ALTER TABLE environment_move_services ADD COLUMN name TEXT NOT NULL DEFAULT '';
ALTER TABLE environment_move_services ADD COLUMN new_name TEXT NOT NULL DEFAULT '';
ALTER TABLE environment_move_services ADD COLUMN new_release_id INTEGER REFERENCES releases (id);
CREATE INDEX environment_move_services_new_release ON environment_move_services (new_release_id) WHERE new_release_id IS NOT NULL;
-- beside: it starts there next to the old one and never stops.
ALTER TABLE environment_move_services ADD COLUMN beside BOOLEAN NOT NULL DEFAULT 0;

-- values_elsewhere: a release made for a move, which has the variables of
-- an environment its service isn't in: until the switch, and for good when
-- the move failed.
ALTER TABLE releases ADD COLUMN values_elsewhere BOOLEAN NOT NULL DEFAULT 0;
