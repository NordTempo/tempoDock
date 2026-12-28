-- +goose Up
-- A snapshot that keeps the data an in-place restore replaced and couldn't
-- put back. Retention leaves it until a later in-place restore succeeds.
ALTER TABLE volume_snapshots ADD COLUMN kept BOOLEAN NOT NULL DEFAULT FALSE;
-- The kept one that holds what the service had when it last wrote its
-- volumes, which hold half-replaced data since.
ALTER TABLE volume_snapshots ADD COLUMN awaited BOOLEAN NOT NULL DEFAULT FALSE;
