-- When a push to what a connection deploys last arrived, so Settings can
-- say whether pushes reach Dock. NULL while none has. last_event can't say
-- it, since a manual deploy replaces it. Older connections start from
-- their last pushed release or skipped push. Only releases after the
-- source was last changed count: an earlier push may have been to another
-- branch.
ALTER TABLE git_connections ADD COLUMN last_push_at DATETIME;
UPDATE git_connections SET last_push_at = (
    SELECT MAX(at) FROM (
        SELECT git_skips.created_at AS at FROM git_skips
        WHERE git_skips.connection_id = git_connections.id
        UNION ALL
        SELECT releases.created_at FROM releases
        WHERE releases.service_id = git_connections.service_id
          AND releases.source = 'upload'
          AND releases.created_by LIKE git_connections.provider || ':%'
          AND releases.created_at >= git_connections.created_at
          AND releases.created_at >= COALESCE((
              SELECT MAX(audit_events.created_at) FROM audit_events
              JOIN environments ON environments.id = audit_events.environment_id
              JOIN services ON services.environment_id = environments.id
              WHERE services.id = git_connections.service_id
                AND audit_events.project_id = environments.project_id
                AND audit_events.action = 'git.update'
                AND audit_events.summary LIKE 'source is now %'
                AND audit_events.target LIKE '%/' || services.name), '')));
