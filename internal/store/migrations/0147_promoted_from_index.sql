-- Releases by the release they were promoted from: deleting an
-- environment unlinks the releases promoted from its own (deleteUnlinks
-- in project_delete.go), and SQLite's foreign key check looks them up on
-- every release delete. Few releases are promoted, so the index is
-- partial.
CREATE INDEX releases_promoted_from ON releases (promoted_from_release_id) WHERE promoted_from_release_id IS NOT NULL;
