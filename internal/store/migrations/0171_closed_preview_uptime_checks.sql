-- Closed previews kept their uptime checks, which nothing probes or shows
-- and which counted toward their organization's limit. Closing a preview
-- removes them now; these are the ones left from before.
DELETE FROM uptime_checks WHERE service_id IN (
    SELECT services.id FROM previews
    JOIN environments ON environments.id = previews.environment_id
    JOIN services ON services.environment_id = environments.id
    WHERE environments.archived_at IS NOT NULL);
