-- A database several projects use is a service in a project of its own,
-- of kind 'database', which holds nothing else.
ALTER TABLE projects ADD COLUMN kind TEXT NOT NULL DEFAULT 'project' CHECK (kind IN ('project', 'database'));
