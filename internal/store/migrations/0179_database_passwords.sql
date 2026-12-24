-- A connection's login before its latest new password. It works until
-- nothing runs with it any more.
ALTER TABLE database_connections ADD COLUMN old_login TEXT NOT NULL DEFAULT '';
ALTER TABLE database_connections ADD COLUMN password_set_at DATETIME;

-- The logins that new passwords replaced: releases from before have them.
CREATE TABLE replaced_database_logins (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    connection_id INTEGER NOT NULL REFERENCES database_connections (id) ON DELETE CASCADE,
    login         TEXT NOT NULL,
    password      BLOB NOT NULL
);
CREATE INDEX replaced_database_logins_connection ON replaced_database_logins (connection_id);
