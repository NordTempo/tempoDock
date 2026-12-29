-- name: CreateSnapshot :one
INSERT INTO volume_snapshots (service_id, server_id, trigger, status, volumes, note, created_by, started_at)
VALUES (?, ?, ?, 'running', ?, ?, ?, ?)
RETURNING *;

-- name: FinishSnapshot :exec
UPDATE volume_snapshots SET status = ?, size_bytes = ?, paused_ms = ?, error = ?, log = ?, finished_at = ? WHERE id = +?;

-- name: GetSnapshot :one
SELECT * FROM volume_snapshots WHERE id = +?;

-- name: ListServiceSnapshots :many
-- A service's snapshots, newest first.
SELECT * FROM volume_snapshots WHERE service_id = +? ORDER BY id DESC LIMIT +?;

-- name: ListSafetySnapshots :many
-- The snapshots a service's in-place restores took first and that are
-- still there, newest first: the backup list matches them to its restore
-- runs (safetySnapshots). Walks volume_snapshots_service.
SELECT id, note, started_at FROM volume_snapshots
WHERE service_id = +? AND trigger = 'before_restore' AND status = 'ready'
ORDER BY id DESC LIMIT +?;

-- name: ListExpiredSnapshots :many
-- Finished snapshots taken, and released if they were kept, before a time,
-- oldest first, for retention.
-- Ordered by started_at so it seeks volume_snapshots_started instead of
-- scanning the table in ID order.
SELECT * FROM volume_snapshots
WHERE started_at < +sqlc.arg(before) AND status != 'running' AND NOT kept
  AND (released_at IS NULL OR released_at < +sqlc.arg(before))
ORDER BY started_at, id LIMIT +sqlc.arg(max);

-- name: ListKeptSnapshots :many
-- A service's snapshots that retention leaves, oldest first.
SELECT id, volumes, awaited, started_at FROM volume_snapshots WHERE service_id = +? AND kept ORDER BY id;

-- name: KeepSnapshot :exec
UPDATE volume_snapshots SET kept = TRUE, awaited = +? WHERE id = +?;

-- name: UseVolumes :many
-- Something writes a service's volumes, so what they hold now counts.
-- Returns the snapshot that was awaited, if any.
UPDATE volume_snapshots SET awaited = FALSE WHERE service_id = +? AND awaited RETURNING id;

-- name: ReleaseKeptSnapshot :exec
UPDATE volume_snapshots SET kept = FALSE, released_at = +? WHERE id = +?;

-- name: DeleteSnapshot :exec
DELETE FROM volume_snapshots WHERE id = +?;

-- name: FailRunningSnapshots :execrows
UPDATE volume_snapshots SET status = 'failed', error = ?, finished_at = ? WHERE status = 'running';

-- name: CreateSnapshotRestore :one
INSERT INTO volume_snapshot_restores (snapshot_id, service_id, to_service_id, in_place, safety_id, status, created_by, started_at)
VALUES (?, ?, ?, ?, ?, 'running', ?, ?)
RETURNING *;

-- name: FinishSnapshotRestore :exec
-- After one in place that failed, the snapshot to restore is the awaited one.
UPDATE volume_snapshot_restores SET status = ?, error = ?, finished_at = ?, safety_id = COALESCE((
    SELECT s.id FROM volume_snapshots s
    WHERE s.service_id = volume_snapshot_restores.service_id AND s.awaited AND volume_snapshot_restores.in_place
), safety_id) WHERE volume_snapshot_restores.id = +?;

-- name: ListServiceSnapshotRestores :many
-- A service's restores (into it, or from its snapshots), newest first.
SELECT * FROM volume_snapshot_restores WHERE service_id = +? ORDER BY id DESC LIMIT +?;

-- name: ListRunningSnapshotRestores :many
SELECT * FROM volume_snapshot_restores WHERE status = 'running';

-- name: GetSnapshotRestoreInto :one
-- The newest snapshot restore that made the service (into a new service,
-- not in place).
SELECT * FROM volume_snapshot_restores
WHERE to_service_id = +? AND in_place = 0
ORDER BY id DESC LIMIT 1;

-- name: StartVolumeReplacement :exec
-- Notes that a service's volumes are about to be replaced, and the
-- snapshot and archive that keep what they hold.
INSERT OR REPLACE INTO volume_replacements (service_id, safety_id, archive, ran) VALUES (?, ?, ?, ?);

-- name: EndVolumeReplacement :exec
DELETE FROM volume_replacements WHERE service_id = +?;

-- name: ListVolumeReplacements :many
-- The replacements that were running, with their snapshots: at start-up,
-- the ones that were cut off.
SELECT sqlc.embed(volume_snapshots), volume_replacements.archive, volume_replacements.ran FROM volume_replacements
JOIN volume_snapshots ON volume_snapshots.id = volume_replacements.safety_id;
