-- A database made for a pull request's preview goes when the preview does.
ALTER TABLE shared_databases ADD COLUMN preview BOOLEAN NOT NULL DEFAULT 0;
CREATE INDEX shared_databases_preview ON shared_databases (id) WHERE preview = 1;
