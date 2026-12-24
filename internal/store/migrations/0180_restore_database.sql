-- The one database of a shared database's backup that a restore brought
-- back, in place; empty for any other run.
ALTER TABLE backups ADD COLUMN database TEXT NOT NULL DEFAULT '';
