-- Services follow repositories on GitLab and Gitea or Forgejo too (ADR
-- 2026-12-15-git-hosts): the connection's provider, and the host's base
-- URL (empty for github.com).
ALTER TABLE git_connections ADD COLUMN provider TEXT NOT NULL DEFAULT 'github' CHECK (provider IN ('github', 'gitlab', 'gitea'));
ALTER TABLE git_connections ADD COLUMN host_url TEXT NOT NULL DEFAULT '';
