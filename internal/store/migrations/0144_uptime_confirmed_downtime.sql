-- Confirmed downtime (ADR 0055, "Confirmed downtime", 2026-11-28): a
-- check is down after failures failed probes in a row, retried every
-- retry_s seconds after a failure, and (with confirm) once more from a
-- second server before it is. slow_ms, when above 0, fails an answer
-- slower than that. Existing checks take the new defaults: three failures
-- instead of two.
ALTER TABLE uptime_checks ADD COLUMN failures INTEGER NOT NULL DEFAULT 3;
ALTER TABLE uptime_checks ADD COLUMN retry_s INTEGER NOT NULL DEFAULT 20;
ALTER TABLE uptime_checks ADD COLUMN slow_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE uptime_checks ADD COLUMN confirm BOOLEAN NOT NULL DEFAULT 1;

-- What happened to a check besides its probe counts: a confirmed down
-- (from its first failed probe until the next success; ended_at null
-- while it lasts), a blip (failures that never got confirmed) and a
-- probe problem (the second server's probe passed, so the prober's side
-- failed). Blips and probe problems of one check close together are one
-- row counted up (count). Status pages' day colours and percentages read
-- the downs; the check's history shows the rest.
CREATE TABLE uptime_events (
    id         INTEGER PRIMARY KEY,
    check_id   INTEGER NOT NULL REFERENCES uptime_checks (id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('down', 'blip', 'probe_problem')),
    started_at TIMESTAMP NOT NULL,
    ended_at   TIMESTAMP,
    count      INTEGER NOT NULL DEFAULT 1,
    error      TEXT NOT NULL DEFAULT '',
    -- server probed (its name: shown to operators only), other the
    -- server whose probe passed, for a probe problem.
    server     TEXT NOT NULL DEFAULT '',
    other      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX uptime_events_check ON uptime_events (check_id, kind, started_at);
CREATE INDEX uptime_events_ended ON uptime_events (ended_at);

-- The downs so far are the checks' uptime_down alerts: from opening
-- until the condition cleared (cleared_at; alerts settle before they
-- resolve, ADR 0097), or until resolved for alerts from before settling;
-- open while neither.
-- Status pages recolour their history from these at once.
INSERT INTO uptime_events (check_id, kind, started_at, ended_at, server)
SELECT uc.id, 'down', a.opened_at, CASE WHEN a.resolved_at IS NULL AND a.cleared_at IS NULL THEN NULL ELSE coalesce(a.cleared_at, a.resolved_at) END, a.server
FROM alerts AS a JOIN uptime_checks AS uc ON a.key = 'uptime:' || uc.id
WHERE a.kind = 'uptime_down';
