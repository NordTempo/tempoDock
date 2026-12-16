-- A root shell on the server from Dock (`dock server shell`, ADR
-- 2026-12-16-host-shell): off on every server until an operator turns it
-- on for that one.
ALTER TABLE servers ADD COLUMN shell BOOLEAN NOT NULL DEFAULT 0;
