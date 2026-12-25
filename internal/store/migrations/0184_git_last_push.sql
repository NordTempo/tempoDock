-- When the host last delivered a push to the branch a connection deploys,
-- so Settings can say whether pushes reach Dock. NULL while none has:
-- a tag never gets one. last_event can't say it, since a manual deploy
-- replaces it. Older connections start from their last pushed release.
ALTER TABLE git_connections ADD COLUMN last_push_at DATETIME;
UPDATE git_connections SET last_push_at = (
    SELECT MAX(releases.created_at) FROM releases
    WHERE releases.service_id = git_connections.service_id
      AND releases.created_at >= git_connections.created_at
      AND releases.created_by LIKE git_connections.provider || ':%');
