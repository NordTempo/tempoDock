-- +goose Up
-- When a kept snapshot went back to retention, which leaves it for
-- snapshot_days more. NULL was never kept, or still is.
ALTER TABLE volume_snapshots ADD COLUMN released_at TIMESTAMP;
