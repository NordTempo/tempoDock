-- +goose Up
-- A move of services to another project's environment is a move of the
-- environment they leave with to_environment_id set: it holds both
-- environments, and only the services it names move. Both servers are the
-- one they stay on.
ALTER TABLE environment_moves ADD COLUMN to_environment_id INTEGER REFERENCES environments (id);
CREATE INDEX environment_moves_to_environment ON environment_moves (to_environment_id) WHERE to_environment_id IS NOT NULL;
