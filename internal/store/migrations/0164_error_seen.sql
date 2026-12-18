-- When each person last looked at their org's errors (ADR
-- 2026-12-18-errors-page-shows-what-changed), and the issues spiking
-- then (a JSON array of IDs): the Errors page shows what changed since.
CREATE TABLE error_seen (
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    org_id  INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    seen_at DATETIME NOT NULL,
    spiking TEXT NOT NULL DEFAULT '[]',
    PRIMARY KEY (user_id, org_id)
) WITHOUT ROWID;

-- When Dock wrote an issue, which is later than its first error when the
-- error waited for its release to finish; NULL for older issues.
ALTER TABLE error_issues ADD COLUMN created_at DATETIME;
