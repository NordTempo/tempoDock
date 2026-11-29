# 0115: Data access is a grant

Status: accepted (Saile, 2026-11-29, from the plan the agent wrote).
Supersedes in part [0016](0016-database-panel.md) (the data access
policy, token overrides), [0062](0062-org-alerts-and-operators.md) (the
platform's data default and ceiling) and
[0080](0080-permissions-roles-groups-and-agents.md) (the data policy kept
deciding data access; Data panel roles only bounded giving).

## Context

[0080](0080-permissions-roles-groups-and-agents.md) set out to replace
the eight ways Dock decided who may do what with groups and grants. Data
access was left behind: the data access policy ([0016](0016-database-panel.md)
section 4) kept deciding it, from a person's role boiled down out of their
grants (read, deploy, admin) and three subjects (role:read, role:deploy,
tokens), at the org's default, a project or an environment, under the
platform's default and ceiling ([0062](0062-org-alerts-and-operators.md)),
with per-token overrides, the creator cap, and a personal agent judged by
its person's role (0080, amended 2026-11-17). The role editor offered the
Data panel role, but it decided nothing (0080, amended 2026-11-18).

Saile, looking at Settings › Data access: "we have roles, groups etc which
is nice, but we also have data access stuff. whats that all about?" To
answer "can this person read production data in shop?" took six places,
and a custom group or a grant on one project changed nothing unless it
changed the boiled-down role.

## Decision

1. **The Data panel role decides**, like every other role: its levels
   (schema < read < propose < write < full) held through a group or a
   grant, at the org, a project or an environment, for the environment
   kinds the grant names. `full` is write with sensitive columns visible.
2. **Sensitive columns** is a new built-in role, `sensitive`, holding
   `data.sensitive` alone, standalone like Approver: "read with sensitive
   columns visible" is `data:read` plus `sensitive`, which levels that only
   add can't say.
3. **Approving** changesets follows `data.approve` (Approver, Full access).
   **Managing** the panel (setup, marking sensitive columns or keys,
   query stats) takes `data.write` and `data.sensitive`: Data panel full,
   no longer admin by role. Only Admins hold it in a new org.
4. **Seeded groups**: Developers hold `data:read` on other environments
   and previews (`seededGroup.data`), Viewers nothing, Admins all through
   Full access: the policy's built-in default, now a grant the org sees
   and changes. A token's scope gives no data role (the `tokens` rule's
   default was none).
5. **Rules kept in code**, shown as steps in an explanation: an org agent
   only proposes on production; it never gets more than its creator holds
   there now, and none once they left the org (the creator cap, judged on
   the creator's grants); a locked environment makes tokens propose; a
   suspended org only reads; agents never tunnel to production. A personal
   agent's Data panel setting below full masks sensitive columns, as
   `capAgentData` did (`capOf`).
6. **Both modes of the model**: grants decide data access in shadow mode
   too. A person in an org without groups falls back to their role
   (admin all, deploy read outside production). The shadow no longer
   compares data access.
7. **The platform's data default and ceiling go.** Dock is self-hosted
   for its operators and their own teams, so the operator and the org
   admins are the same people; seeded groups replace the default.
8. **Gone**: the `/data-policy` endpoints, `/console/data-policy`, a
   token's `data` override and `PATCH /tokens/{id}`, `dock db policy`
   (a hidden stub names the grant to make), `dock token update` and the
   `--data-*` flags, the org and console Data access pages, `shadowData`,
   `dataScope`, `capAgentData`. Settings › Data access now lists every
   grant that gives data access (`GET /data-access`, `DataGrants`) and
   gives more to a group, a person or a token. `dock db status` names the
   grants behind the caller's access (`DataPermissionStep.From`).

### The conversion

Migration 0148 marks every org that exists (`orgs.data_policy_pending`);
on the next start, after groups are seeded and tokens granted,
`convertDataPolicies` turns each org's policy into grants in one
transaction and writes what it did to the org's audit log (`data.policy`):

- Developers follow role:deploy's rules and Viewers role:read's: org
  default, else the platform's default, else the built-in one, under the
  platform's ceiling.
- Each org agent gets its override or the tokens rule, no more than its
  scope's subject gets, under the ceiling for tokens, at its limit's
  place; admin-scope tokens have Full access already.
- Grants only add, so a rule giving less than a wider one (a lowering
  rule) can't be one wide grant. `planGrants` grants each place the
  lowest anything under it wants, then more below where it is wanted:
  every environment gets exactly what the policy gave it. The audit entry
  says when that leaves later projects with less than the old default.
- Grants that named a Data panel role, and custom roles' Data panel
  parts, gave nothing before and would have given access now: the
  conversion removes them and lists each.
- Not exact: people the policy judged as deploy users without being in
  Developers (a custom group holding all of it) lose that access, and an
  org that removed its Developers or Viewers group loses those rules; the
  summary says so for the latter.

`data_policy_rules`, `platform_data_policy` and `tokens.data_*` stay,
read only by the conversion, until a later migration drops them once
every install has started a version with it.

## Consequences

- One place answers who may touch data: groups and grants, shown in
  Settings › Data access, `dock can` and `dock db status`.
- Full access on a project, and Approvers, now reach that project's data
  (approving changesets, everything for Full access): what their names
  say, but more than before.
- Deciding data access for a person or a personal agent needs no query
  (it was one for the rules); an org agent's needs three (token, creator,
  creator's grants), as before.
- Scripts that ran `dock db policy` or `dock token update --data-*` break;
  the stub says what to run instead.
