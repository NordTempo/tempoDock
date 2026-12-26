-- +goose Up
-- values_elsewhere: a release made for a move of its service to another
-- project, which has the variables of an environment the service isn't in:
-- until it moved, and for good when the move failed.
ALTER TABLE releases ADD COLUMN values_elsewhere BOOLEAN NOT NULL DEFAULT 0;
