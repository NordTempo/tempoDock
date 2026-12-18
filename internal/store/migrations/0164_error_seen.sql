-- When each person last looked at their org's errors (ADR
-- 2026-12-18-errors-page-shows-what-changed), and the issues spiking
-- then (a JSON array of IDs) and the newest issue Dock had written: the
-- Errors page shows what changed since.
CREATE TABLE error_seen (
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    org_id  INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    seen_at DATETIME NOT NULL,
    spiking TEXT NOT NULL DEFAULT '[]',
    last_issue INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (user_id, org_id)
) WITHOUT ROWID;
