-- +goose Up
-- When a snapshot that retention had to leave went back to it, and when the
-- one of the data that was replaced then did. Both stay snapshot_days more.
ALTER TABLE volume_snapshots ADD COLUMN released_at TIMESTAMP;
