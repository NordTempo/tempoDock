-- Watch paths (ADR 2026-12-16-watch-paths): the globs, one per line, a
-- push must change for it to deploy the service; empty watches the
-- build directory (the whole repository without one).
ALTER TABLE git_connections ADD COLUMN watch TEXT NOT NULL DEFAULT '';

-- Pushes skipped because they changed nothing watched, newest 20 per
-- connection, so History can say why a push didn't deploy. A manual
-- deploy of one removes it.
CREATE TABLE git_skips (
    id            INTEGER PRIMARY KEY,
    connection_id INTEGER NOT NULL REFERENCES git_connections (id) ON DELETE CASCADE,
    sha           TEXT NOT NULL,
    message       TEXT NOT NULL DEFAULT '',
    author        TEXT NOT NULL DEFAULT '',
    reason        TEXT NOT NULL,
    created_at    TIMESTAMP NOT NULL
);
CREATE INDEX git_skips_connection ON git_skips (connection_id, id);
