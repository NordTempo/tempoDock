-- Whether a channel sends error alerts (new_error, error_regressed,
-- error_spike; ADR 2026-12-18-quieting-errors): a channel opts in, and
-- every channel there is now starts with them off.
ALTER TABLE alert_channels ADD COLUMN errors BOOLEAN NOT NULL DEFAULT 0;
