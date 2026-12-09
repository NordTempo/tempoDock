package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Groups and grants decide what a person may do in an org (ADR 0080,
// phase 4): the role grants of their groups and their own one-off ones.
// Every org starts with four groups; a person's role (`dock org member role`, an
// invite's role) puts them in Admins, Developers or Viewers.

type seededGroup struct {
	key, name string

	role  apitypes.Scope
	roles []string
	// data is the Data panel role it holds outside production (other
	// environments and previews), "" for none (ADR 0115).
	data string
}

const seedDataKinds = int64(kindOther | kindPreviews)

var seededGroups = []seededGroup{
	{"admins", "Admins", apitypes.ScopeAdmin, []string{"full"}, ""},
	{"developers", "Developers", apitypes.ScopeDeploy, []string{
		"deploy:edit", "variables:edit", "logs:edit", "domains:edit", "status_pages:post", "alerts:resolve", "analytics:edit", "activity:view",
	}, "data:read"},
	{"viewers", "Viewers", apitypes.ScopeRead, []string{
		"deploy:view", "variables:view", "logs:view", "domains:view", "status_pages:view", "alerts:view", "analytics:view", "activity:view",
	}, ""},
	{"approvers", "Approvers", "", []string{"approver"}, ""},
}

func rolePerms(role string) (Perms, bool) {
	key, level, _ := strings.Cut(role, ":")
	return builtinRole(key, level)
}

func seedPerms(key string) Perms {
	for _, g := range seededGroups {
		if g.key != key {
			continue
		}
		var s Perms
		for _, r := range g.roles {
			p, ok := rolePerms(r)
			if !ok {
				panic("seeded group " + key + ": no built-in role " + r)
			}
			s |= p
		}
		return s
	}
	panic("no seeded group " + key)
}

func seedGroups(ctx context.Context, q *store.Queries, orgID int64) error {
	for _, sg := range seededGroups {
		g, err := q.CreateGroup(ctx, store.CreateGroupParams{OrgID: orgID, Name: sg.name, Seeded: &sg.key})
		if err != nil {
			return fmt.Errorf("seed group %s: %w", sg.name, err)
		}
		for _, r := range sg.roles {
			if _, err := q.CreateGrant(ctx, store.CreateGrantParams{OrgID: orgID, GroupID: &g.ID, Role: r, Kinds: allKinds, GrantedBy: "system"}); err != nil {
				return err
			}
		}
		if sg.data != "" {
			if _, err := q.CreateGrant(ctx, store.CreateGrantParams{OrgID: orgID, GroupID: &g.ID, Role: sg.data, Kinds: seedDataKinds, GrantedBy: "system"}); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedAccess gives every org that has no groups yet (orgs from before
// ADR 0080's phase 4) its four groups, puts its members in them by their
// role, and gives operators who joined for a while Full access until then,
// each org in one transaction. Starting again finds nothing to do.
func (c *Core) seedAccess(ctx context.Context) error {
	orgs, err := c.store.ListOrgsWithoutGroups(ctx)
	if err != nil {
		return err
	}
	for _, orgID := range orgs {
		err := c.store.Tx(ctx, func(q *store.Queries) error {
			if err := seedGroups(ctx, q, orgID); err != nil {
				return err
			}
			members, err := q.ListOrgMemberRoles(ctx, orgID)
			if err != nil {
				return err
			}
			for _, m := range members {
				if m.ExpiresAt != nil {
					// An operator who joined for a while (ADR 0062).
					if _, err := q.CreateGrant(ctx, store.CreateGrantParams{OrgID: orgID, UserID: &m.UserID, Role: "full", Kinds: allKinds,
						ExpiresAt: m.ExpiresAt, Via: ptr("operator"), GrantedBy: "system"}); err != nil {
						return err
					}
					continue
				}
				if err := placeInRoleGroup(ctx, q, orgID, m.UserID, apitypes.Scope(m.Role), "system"); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("seed the groups of org %d: %w", orgID, err)
		}
	}
	return nil
}

func placeInRoleGroup(ctx context.Context, q *store.Queries, orgID, userID int64, role apitypes.Scope, by string) error {
	if err := q.RemoveFromRoleGroups(ctx, store.RemoveFromRoleGroupsParams{UserID: userID, OrgID: orgID}); err != nil {
		return err
	}
	for _, sg := range seededGroups {
		if sg.role != role {
			continue
		}
		g, err := q.GetSeededGroup(ctx, store.GetSeededGroupParams{OrgID: orgID, Seeded: &sg.key})
		if err == nil {
			return q.AddGroupMember(ctx, store.AddGroupMemberParams{GroupID: g.ID, UserID: userID})
		}
		if !store.IsNotFound(err) {
			return err
		}
		for _, r := range sg.roles {
			if _, err := q.CreateGrant(ctx, store.CreateGrantParams{OrgID: orgID, UserID: &userID, Role: r, Kinds: allKinds, Via: ptr("role"), GrantedBy: by}); err != nil {
				return err
			}
		}
		if sg.data != "" {
			if _, err := q.CreateGrant(ctx, store.CreateGrantParams{OrgID: orgID, UserID: &userID, Role: sg.data, Kinds: seedDataKinds, Via: ptr("role"), GrantedBy: by}); err != nil {
				return err
			}
		}
		return nil
	}
	return invalid("role %q isn't one; use read, deploy or admin", role)
}

func joinOrgMember(ctx context.Context, q *store.Queries, orgID, userID int64, role apitypes.Scope) error {
	if err := q.AddOrgMember(ctx, store.AddOrgMemberParams{OrgID: orgID, UserID: userID, Role: string(role)}); err != nil {
		return err
	}
	return placeInRoleGroup(ctx, q, orgID, userID, role, "system")
}

func (c *Core) leaveOrgMember(ctx context.Context, orgID, userID int64) (invites int64, err error) {
	err = c.store.Tx(ctx, func(q *store.Queries) error {
		if _, err := q.RemoveOrgMember(ctx, store.RemoveOrgMemberParams{OrgID: orgID, UserID: userID}); err != nil {
			return err
		}
		if err := leaveOrgAccess(ctx, q, orgID, userID); err != nil {
			return err
		}
		invites, err = endInvitesBy(ctx, q, orgID, userID)
		return err
	})
	return invites, err
}

func endInvitesBy(ctx context.Context, q *store.Queries, orgID, userID int64) (int64, error) {
	return q.RevokeOrgInvitesBy(ctx, store.RevokeOrgInvitesByParams{Now: ptr(now()), OrgID: orgID, UserID: userID})
}

func invitesNote(n int64) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "; the open invite they made ended"
	}
	return fmt.Sprintf("; the %d open invites they made ended", n)
}

func leaveOrgAccess(ctx context.Context, q *store.Queries, orgID, userID int64) error {
	if err := q.RemoveFromOrgGroups(ctx, store.RemoveFromOrgGroupsParams{UserID: userID, OrgID: orgID}); err != nil {
		return err
	}
	return q.DeleteUserGrants(ctx, store.DeleteUserGrantsParams{UserID: &userID, OrgID: orgID})
}

const (
	kindProduction uint8 = 1
	kindOther      uint8 = 2
	kindPreviews   uint8 = 4
	allKinds             = int64(kindProduction | kindOther | kindPreviews)
)

func envKind(e store.Environment) uint8 {
	switch {
	case e.Preview:
		return kindPreviews
	case e.Kind == string(apitypes.KindProduction):
		return kindProduction
	}
	return kindOther
}

func (c *Core) loadAccess(ctx context.Context, a Actor) (Actor, error) {
	rows, err := c.store.ListUserGrants(ctx, store.ListUserGrantsParams{UserID: &a.UserID, OrgID: a.OrgID, Now: ptr(now().Unix())})
	if err != nil {
		return a, err
	}
	if len(rows) == 0 {
		n, err := c.store.CountGroups(ctx, a.OrgID)
		if err != nil || n == 0 {
			return a, err
		}
	}
	entries := make([]grantEntry, 0, len(rows))
	for _, r := range rows {
		perms, ok := grantPerms(r.Role, r.Parts)
		if !ok {
			c.log.Warn("a grant names no built-in role; it gives nothing", "role", r.Role, "org", a.OrgID)
			continue
		}
		entries = append(entries, grantEntry{project: deref(r.ProjectID), env: deref(r.EnvironmentID), kinds: uint8(r.Kinds), perms: perms})
	}
	if a.isPersonalAgent() {

		settings, err := c.store.ListAgentSettings(ctx, store.ListAgentSettingsParams{UserID: a.UserID, OrgID: a.OrgID, TokenID: &a.TokenID})
		if err != nil {
			return a, err
		}
		rules, err := c.orgRules(ctx, a.OrgID)
		if err != nil {
			return a, err
		}
		cp := capOf(settings, rules, true)
		entries, a.agent = cp.capEntries(entries), &cp
	} else if a.Kind == "token" && a.approver {
		// An approver login is its person, not their agent, but the
		// organization's agent rules hold every token.
		rules, err := c.orgRules(ctx, a.OrgID)
		if err != nil {
			return a, err
		}
		if len(rules) > 0 {
			cp := capOf(nil, rules, false)
			entries, a.agent = cp.capEntries(entries), &cp
		}
	}
	if !c.enforceGrants.Load() {

		a.grants, a.watchGrants = entries, true
		return a, nil
	}
	org := orgWide(entries)

	if a.isPersonalAgent() {
		org |= everyKind(entries)
	}
	summary := summaryOf(org)

	a.Scope = summary
	a.grants, a.hasGrants = entries, true
	return a, nil
}

func orgWide(entries []grantEntry) Perms {
	var org Perms
	for _, g := range entries {
		if g.project == 0 && g.env == 0 && g.kinds == uint8(allKinds) {
			org |= g.perms
		}
	}
	return org
}

func summaryOf(org Perms) apitypes.Scope {
	switch admins, devs := seedPerms("admins")&^dataPerms, seedPerms("developers")&^dataPerms; {
	case org&admins == admins:
		return apitypes.ScopeAdmin
	case org&devs == devs:
		return apitypes.ScopeDeploy
	}
	return apitypes.ScopeRead
}

func (a Actor) grantAllows(need apitypes.Scope, action string, project, env int64, kind uint8) bool {
	perm, ok := permOf(a, actionKey{need, action}, placeOf(project, env))
	if !ok {
		return false
	}
	for _, g := range a.grants {
		if modelAllows(g, perm, project, env, kind) {
			return true
		}
	}
	return false
}

func (a Actor) holdsAnywhere(need apitypes.Scope, action string) bool {
	perm, ok := permOf(a, actionKey{need, action}, "the org")
	if !ok {
		return false
	}
	for _, g := range a.grants {
		if g.perms.has(perm) {
			return true
		}
	}
	return false
}

func (a Actor) holdsAt(p Perm, projectID, envID int64, kind uint8) bool {
	if !a.hasGrants {
		return true
	}
	for _, g := range a.grants {
		if modelAllows(g, p, projectID, envID, kind) {
			return true
		}
	}
	return false
}

func (c *Core) envKinds(ctx context.Context, a Actor) (map[int64]uint8, error) {
	if !a.hasGrants {
		return nil, nil
	}
	rows, err := c.store.ListOrgEnvironments(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]uint8, len(rows))
	for _, e := range rows {
		out[e.ID] = envKind(store.Environment{Kind: e.Kind, Preview: e.Preview})
	}
	return out, nil
}

func (c *Core) envKindOf(ctx context.Context, a Actor, envID int64) (uint8, error) {
	if !a.hasGrants || envID == 0 {
		return 0, nil
	}
	e, err := c.store.GetEnvironment(ctx, envID)
	if err != nil {
		return 0, err
	}
	return envKind(e), nil
}

func (a Actor) seesProject(projectID int64) bool {
	if !a.hasGrants {
		return a.ProjectID == 0 || a.ProjectID == projectID
	}
	for _, g := range a.grants {
		if g.perms.has(PermEnvView) && (g.project == 0 || g.project == projectID) {
			return true
		}
	}
	return false
}

func (a Actor) seesEnv(projectID, envID int64) bool {
	if !a.hasGrants {
		return (a.ProjectID == 0 || a.ProjectID == projectID) && (a.EnvironmentID == 0 || a.EnvironmentID == envID)
	}
	for _, g := range a.grants {
		if g.perms.has(PermEnvView) && (g.project == 0 || g.project == projectID) && (g.env == 0 || envID == 0 || g.env == envID) {
			return true
		}
	}
	return false
}

func (a Actor) refuseGrant(need apitypes.Scope, action, place string) error {
	where := "here"
	if place != "" {
		where = "in " + place
	}
	perm, ok := permFor(actionKey{need, action})
	if !ok {
		return a.refuse(apitypes.Refusal{
			DecidedBy: apitypes.RefusedGrants, Action: action, Place: place,
			Reason: fmt.Sprintf("Dock can't decide %s %s: the check names no permission, a bug in Dock", action, where),
			Fix:    "tell the server's operator; Dock's log names the check",
		})
	}
	r := apitypes.Refusal{
		DecidedBy: apitypes.RefusedGrants, Action: action, Need: perm.String(), Place: place,
		Reason: fmt.Sprintf("%s can't do %s %s: it needs %s, which none of their groups or grants gives there", a, action, where, perm),
		Fix:    fmt.Sprintf("someone who manages the members of %s adds them to a group that has it, in Settings › Members (`dock group add <group> %s`)", a.orgName(), a.who()),
	}
	switch {
	case !a.actsForPerson():

		r.Reason = fmt.Sprintf("%s can't do %s %s: it needs %s, which none of its grants or groups gives there, or the organization's agent rules keep agents from it", a, action, where, perm)
		r.Fix = fmt.Sprintf("an admin of %s gives the token a role there (`dock token grant %s <role>`, or `dock group add <group> --agent %s`), or changes the agent rules in Settings › Agent rules", a.orgName(), a.Name, a.Name)
	case a.agent != nil:

		r.Reason = fmt.Sprintf("%s can't do %s %s: it needs %s, which their groups and grants don't give there, or their agent setting or the organization's agent rules keep their agents from it", a, action, where, perm)
		r.Fix = fmt.Sprintf("if %s holds it, they loosen their agent setting on their Account page in the browser (an admin changes the agent rules in Settings › Agent rules); otherwise %s", a.who(), r.Fix)
	}
	return a.refuse(r)
}

func (a Actor) approves(projectID, envID int64, kind uint8) bool {
	if !a.hasGrants {
		return rank(a.Scope) >= rank(apitypes.ScopeAdmin)
	}
	for _, g := range a.grants {
		if projectID == 0 && g.perms.has(PermApprove) || modelAllows(g, PermApprove, projectID, envID, kind) {
			return true
		}
	}
	return false
}

// Holds reports whether the actor holds p anywhere in its org: a person
// whose grants decide, from them; anyone else (tokens, a person while the
// model only watches), from their scope's seeded group, but the Data
// panel's permissions from their grants in either mode (dataHeld). For
// listing what an actor could do (MCP's tools/list); each check still
// decides at its place.
func (a Actor) Holds(p Perm) bool {
	if dataPerms.has(p) && !a.hasGrants {
		if !a.watchGrants {
			return true
		}
		for _, g := range a.grants {
			if g.perms.has(p) {
				return true
			}
		}
		return false
	}
	if !a.hasGrants {
		return seededPerms(a.Scope).has(p)
	}
	for _, g := range a.grants {
		if g.perms.has(p) {
			return true
		}
	}
	return false
}

// ChangesSomewhere reports whether a holds a permission that changes
// something anywhere, for the MCP tool list: a person whose grants change
// one environment only still keeps the write tools, whatever the org-wide
// summary in Scope says.
func (a Actor) ChangesSomewhere() bool {
	if !a.hasGrants {
		return rank(a.Scope) > rank(apitypes.ScopeRead)
	}
	for _, g := range a.grants {
		for p := range permCount {
			if g.perms.has(p) && !permTable[p].read {
				return true
			}
		}
	}
	return false
}

// ScopeHolds reports whether a scope's seeded group holds p: what a token
// of that scope may do, for checks of what tools declare.
func ScopeHolds(s apitypes.Scope, p Perm) bool { return seededPerms(s).has(p) }
