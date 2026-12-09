-- Phone approvals (ADR 2026-12-09-phone-approvals): a browser login can
-- ask to approve access requests, which the approval page says, and the
-- token it gives may then decide them. No other token may.
ALTER TABLE cli_logins ADD COLUMN approver BOOLEAN NOT NULL DEFAULT 0;
ALTER TABLE tokens ADD COLUMN approver BOOLEAN NOT NULL DEFAULT 0;
