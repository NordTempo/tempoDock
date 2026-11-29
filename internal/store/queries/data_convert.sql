-- The data access policy's conversion into grants at start (ADR 0115):
-- the orgs still holding a policy, their rules and the org agents whose
-- data access it decided.

-- name: ListOrgsDataPolicyPending :many
SELECT id FROM orgs WHERE data_policy_pending = 1 ORDER BY id;

-- name: ListOrgDataPolicyRules :many
-- Every rule an org set, at every scope.
SELECT * FROM data_policy_rules WHERE org_id = +?;

-- name: ListOrgAgentTokens :many
-- An org's own tokens (agents, not `dock login`s), revoked ones left out.
SELECT * FROM tokens
WHERE org_id = +? AND origin = 'manual' AND platform IS NULL AND revoked_at IS NULL
ORDER BY id;

-- name: SetOrgDataPolicyConverted :exec
UPDATE orgs SET data_policy_pending = 0 WHERE id = +?;
