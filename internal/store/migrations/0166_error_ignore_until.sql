-- How long an error issue stays ignored (ADR 2026-12-18-quieting-errors):
-- until a time, until its count reaches ignored_until_count, or until it
-- spikes. None of them: for good, as every ignore before.
ALTER TABLE error_issues ADD COLUMN ignored_until DATETIME;
ALTER TABLE error_issues ADD COLUMN ignored_until_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE error_issues ADD COLUMN ignored_until_spike BOOLEAN NOT NULL DEFAULT 0;
