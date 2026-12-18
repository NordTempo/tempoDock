-- When each person last looked at their org's errors (ADR
-- 2026-12-18-errors-page-shows-what-changed): the Errors page shows what
-- changed since then.
CREATE TABLE error_seen (
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    org_id  INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    seen_at DATETIME NOT NULL,
    PRIMARY KEY (user_id, org_id)
) WITHOUT ROWID;
