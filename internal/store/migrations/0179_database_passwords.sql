-- A connection's login before its latest new password. It works until
-- nothing runs with it any more.
ALTER TABLE database_connections ADD COLUMN old_login TEXT NOT NULL DEFAULT '';
ALTER TABLE database_connections ADD COLUMN password_set_at DATETIME;
