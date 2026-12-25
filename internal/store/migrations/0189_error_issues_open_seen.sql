-- An org's open issues, last seen first: the errors page and the count in
-- the sidebar stop at the open ones they show, however many resolved ones
-- were seen since.
CREATE INDEX error_issues_open_seen ON error_issues (org_id, last_seen) WHERE resolved_at IS NULL;
