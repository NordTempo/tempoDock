-- Data access moves from the data access policy into groups and grants
-- (ADR 0115). Orgs from before hold their policy until the daemon's next
-- start turns it into grants (convertDataPolicies) and clears this; orgs
-- made after are seeded with their data grants and start at 0.
-- data_policy_rules, platform_data_policy and tokens.data_* are only read
-- by that conversion now; a later migration drops them.
ALTER TABLE orgs ADD COLUMN data_policy_pending INTEGER NOT NULL DEFAULT 0;
UPDATE orgs SET data_policy_pending = 1;
