-- Ignored error issues (ADR 2026-12-15-ignore-errors): an ignored issue
-- is also resolved, keeps counting when seen again, but never regresses,
-- alerts or ages out.
ALTER TABLE error_issues ADD COLUMN ignored_at DATETIME;
ALTER TABLE error_issues ADD COLUMN ignored_by TEXT NOT NULL DEFAULT '';
