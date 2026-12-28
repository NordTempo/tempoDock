-- +goose Up
-- A service whose volumes are being replaced in place, and the snapshot
-- that keeps what they held. A row left at start-up is a replacement that
-- was cut off: once the snapshot is ready the data may be half replaced.
CREATE TABLE volume_replacements (
    service_id INTEGER PRIMARY KEY REFERENCES services (id) ON DELETE CASCADE,
    safety_id  INTEGER NOT NULL REFERENCES volume_snapshots (id) ON DELETE CASCADE,
    -- The point-in-time archive of what they held, '' for none.
    archive    TEXT NOT NULL,
    -- Whether the service ran, so it starts again on what they held.
    ran        BOOLEAN NOT NULL
);
CREATE INDEX volume_replacements_safety ON volume_replacements (safety_id);
