-- Deleting a row has SQLite look for rows that point at it, through each
-- foreign key into its table. Without an index that reads the whole child
-- table for every release, service or environment deleted, all under the
-- write lock (TestForeignKeysHaveAnIndex).
CREATE INDEX service_runs_release ON service_runs (release_id) WHERE release_id IS NOT NULL;
CREATE INDEX alerts_service ON alerts (service_id) WHERE service_id IS NOT NULL;
CREATE INDEX error_issues_environment ON error_issues (environment_id);
CREATE INDEX variables_service ON variables (service_id) WHERE service_id IS NOT NULL;
