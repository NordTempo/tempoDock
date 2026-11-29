package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Data access (ADR 0115): what an actor may do with a database is what
// the Data panel permissions of its groups and grants give in the
// database's environment, decided like every other check. Some rules hold
// whatever the grants say: an org agent never gets more than its creator
// holds there and only proposes changes on production, a locked
// environment makes tokens propose, and a suspended org only reads.

// dataLevels are the Data panel's levels, lowest first, with the
// permission that gives each.
var dataLevels = [...]struct {
	level apitypes.DataLevel
	perm  Perm
}{
	{apitypes.LevelSchema, PermDataSchema},
	{apitypes.LevelRead, PermDataRead},
	{apitypes.LevelPropose, PermDataPropose},
	{apitypes.LevelWrite, PermDataWrite},
}

// levelOf is the highest Data panel level held permissions give.
func levelOf(held Perms) apitypes.DataLevel {
	level := apitypes.LevelNone
	for _, l := range dataLevels {
		if held.has(l.perm) {
			level = l.level
		}
	}
	return level
}

// heldAt is what entries give in one environment of the given kind.
func heldAt(entries []grantEntry, projectID, envID int64, kind uint8) Perms {
	var held Perms
	for _, g := range entries {
		if (g.project == 0 || g.project == projectID) && (g.env == 0 || g.env == envID) && g.kinds&kind != 0 {
			held |= g.perms
		}
	}
	return held
}

// dataHeld is the Data panel permissions the actor holds in es, and
// whether its grants say so. Grants decide in both modes of the
// permission model: the conversion from the data policy made them say
// what it did (dataconvert.go). A person in an org whose groups aren't
// made yet holds their role's: admins everything, deploy read outside
// production, as the seeded groups give.
func (a Actor) dataHeld(es envScope) (Perms, bool) {
	kind := envKind(es.env)
	switch {
	case a.hasGrants || a.watchGrants:
		return heldAt(a.grants, es.project.ID, es.env.ID, kind) & dataPerms, true
	case rank(a.Scope) >= rank(apitypes.ScopeAdmin):
		return dataPerms, false
	case a.Scope == apitypes.ScopeDeploy && kind != kindProduction:
		return permsOf(PermDataSchema, PermDataRead), false
	}
	return 0, false
}

// permissionOf turns held Data panel permissions into what they allow.
// Managing the panel (setting it up, marking sensitive columns) takes
// both writing and seeing sensitive columns: Data panel full.
func permissionOf(held Perms, prod bool) apitypes.DataPermission {
	perm := apitypes.DataPermission{
		Level: levelOf(held), Sensitive: apitypes.SensitiveMasked, ConfirmCommit: prod,
		Approve: held.has(PermDataApprove),
		Manage:  held.has(PermDataWrite) && held.has(PermDataSensitive),
		Why:     []apitypes.DataPermissionStep{},
	}
	if held.has(PermDataSensitive) {
		perm.Sensitive = apitypes.SensitiveVisible
	}
	return perm
}

// accessWords says what a permission allows, for explanations: "read,
// sensitive columns masked", "no access".
func accessWords(perm apitypes.DataPermission) string {
	if perm.Level == apitypes.LevelNone {
		return "no access"
	}
	return fmt.Sprintf("%s, sensitive columns %s", perm.Level, perm.Sensitive)
}

// dataPermission works out what the actor may do with databases in es
// and why. For an org agent it loads the token and its creator's grants
// (three queries); for everyone else none.
func (c *Core) dataPermission(ctx context.Context, a Actor, es envScope) (apitypes.DataPermission, error) {
	prod := es.env.Kind == string(apitypes.KindProduction)
	held, fromGrants := a.dataHeld(es)
	perm := permissionOf(held, prod)
	step := func(src apitypes.DataPermissionSource, detail string) {
		perm.Why = append(perm.Why, apitypes.DataPermissionStep{Source: src, Level: perm.Level, Sensitive: perm.Sensitive, Detail: detail})
	}
	switch {
	case fromGrants:
		step(apitypes.PermissionGrants, fmt.Sprintf("%s give %s in %s", a.grantsWords(), accessWords(perm), es))
	default:
		step(apitypes.PermissionRole, fmt.Sprintf("role %s gives %s in %s", a.Scope, accessWords(perm), es))
	}

	if isAgent(a) {
		capped, why, err := c.creatorCap(ctx, a, es, held)
		if err != nil {
			return perm, err
		}
		if why != "" {
			p := permissionOf(capped, prod)
			perm.Level, perm.Sensitive, perm.Approve, perm.Manage = p.Level, p.Sensitive, p.Approve, p.Manage
			step(apitypes.PermissionCap, why)
		}
		if prod && (perm.Level == apitypes.LevelWrite || perm.Approve) {
			perm.Level, perm.Approve = perm.Level.Min(apitypes.LevelPropose), false
			step(apitypes.PermissionProduction, "tokens only propose changes on production; a person approves them")
		}
	}
	if a.lockedOut(es.env) {
		perm = lockedData(perm, es)
	}
	if a.suspended {
		// ADR 0062: in a suspended org the actor reads, nothing more.
		perm.Level, perm.Approve, perm.Manage = perm.Level.Min(apitypes.LevelRead), false, false
		step(apitypes.PermissionCap, fmt.Sprintf("organization %s is suspended by the platform's operator: data reads only until it is unsuspended", a.OrgSlug))
	}
	return perm, nil
}

// grantsWords names whose grants decided, for explanations.
func (a Actor) grantsWords() string {
	switch {
	case isAgent(a):
		return fmt.Sprintf("token %s's grants and groups", a.Name)
	case a.agent != nil:
		return "your groups and grants, as far as your agent setting and the organization's agent rules let agents use them,"
	}
	return "your groups and grants"
}

// creatorCap bounds an org agent's Data panel permissions by what the
// person who made the token holds in es now: a token never gets more
// than its maker, and none once they have left the org. A token made by
// another token or the system has no maker to bound it. why is empty
// when the cap takes nothing away.
func (c *Core) creatorCap(ctx context.Context, a Actor, es envScope, held Perms) (Perms, string, error) {
	if held == 0 {
		return 0, "", nil
	}
	t, err := c.store.GetToken(ctx, a.TokenID)
	if err != nil {
		return 0, "", fmt.Errorf("load token %d: %w", a.TokenID, err)
	}
	if t.UserID == nil {
		return held, "", nil
	}
	if _, err := c.store.GetMemberRole(ctx, store.GetMemberRoleParams{OrgID: es.project.OrgID, UserID: *t.UserID}); store.IsNotFound(err) {
		return 0, fmt.Sprintf("its creator %s is no longer a member of the organization, so the token gets no data access; an admin makes a new token", t.CreatedBy), nil
	} else if err != nil {
		return 0, "", err
	}
	rows, err := c.store.ListUserGrants(ctx, store.ListUserGrantsParams{UserID: t.UserID, OrgID: es.project.OrgID, Now: ptr(now().Unix())})
	if err != nil {
		return 0, "", err
	}
	entries := make([]grantEntry, 0, len(rows))
	for _, r := range rows {
		if perms, ok := grantPerms(r.Role, r.Parts); ok {
			entries = append(entries, grantEntry{project: deref(r.ProjectID), env: deref(r.EnvironmentID), kinds: uint8(r.Kinds), perms: perms})
		}
	}
	maker := heldAt(entries, es.project.ID, es.env.ID, envKind(es.env))
	if held&^maker == 0 {
		return held, "", nil
	}
	capped := held & maker
	return capped, fmt.Sprintf("capped by what its creator %s holds here now: %s", t.CreatedBy, accessWords(permissionOf(maker&dataPerms, false))), nil
}

// DataLevel is the actor's data access level in an environment, for a
// caller that tailors what it offers to it (the MCP tool list); the data
// operations decide permission themselves.
func (c *Core) DataLevel(ctx context.Context, a Actor, ref EnvRef) (apitypes.DataLevel, error) {
	es, err := c.envFor(ctx, a, ref, apitypes.ScopeRead, "reading data access")
	if err != nil {
		return "", err
	}
	perm, err := c.dataPermission(ctx, a, es)
	return perm.Level, err
}

// lockedData caps a token's data permission in a locked environment (ADR
// 0044) at proposing: its changesets wait for an approval in the Data
// panel, which is the access request for data.
func lockedData(perm apitypes.DataPermission, es envScope) apitypes.DataPermission {
	perm.Level, perm.Approve, perm.Manage = perm.Level.Min(apitypes.LevelPropose), false, false
	perm.Why = append(perm.Why, apitypes.DataPermissionStep{
		Source: apitypes.PermissionLocked, Level: perm.Level, Sensitive: perm.Sensitive,
		Detail: fmt.Sprintf("environment %s is locked: tokens propose changesets someone who may approve there commits", es),
	})
	return perm
}

// isAgent reports whether the actor is a token in its own right. A `dock
// login` token (AuthenticateToken sets its Email) acts for its user.
func isAgent(a Actor) bool { return a.Kind == "token" && a.Email == "" }

// dataSources names the grants that give the actor Data panel
// permissions in es, "Developers: data:read on the org (other,
// previews)", for a database's status (DataInfo). Three queries; a token
// limited by its agent setting or the org's agent rules may hold less of
// them than they give.
func (c *Core) dataSources(ctx context.Context, a Actor, es envScope) ([]string, error) {
	grants, err := c.store.ListOrgGrants(ctx, store.ListOrgGrantsParams{OrgID: es.project.OrgID, Now: ptr(now().Unix())})
	if err != nil {
		return nil, err
	}
	groups, err := c.store.ListGroups(ctx, es.project.OrgID)
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(groups))
	for _, g := range groups {
		names[g.ID] = g.Name
	}
	in := map[int64]bool{} // the actor's groups
	if isAgent(a) {
		agents, err := c.store.ListGroupAgents(ctx, es.project.OrgID)
		if err != nil {
			return nil, err
		}
		for _, m := range agents {
			in[m.GroupID] = in[m.GroupID] || m.TokenID == a.TokenID
		}
	} else {
		members, err := c.store.ListGroupMembers(ctx, es.project.OrgID)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			in[m.GroupID] = in[m.GroupID] || m.UserID == a.UserID
		}
	}
	kind := envKind(es.env)
	var out []string
	for _, r := range grants {
		var who string
		switch {
		case r.GroupID != nil && in[*r.GroupID]:
			who = names[*r.GroupID]
		case isAgent(a) && r.TokenID != nil && *r.TokenID == a.TokenID:
			who = "its own grant"
		case !isAgent(a) && r.UserID != nil && *r.UserID == a.UserID:
			who = "your own grant"
		default:
			continue
		}
		perms, ok := grantPerms(r.Role, r.CustomParts)
		g := grantEntry{project: deref(r.ProjectID), env: deref(r.EnvironmentID), kinds: uint8(r.Kinds), perms: perms}
		if !ok || perms&dataPerms == 0 || heldAt([]grantEntry{g}, es.project.ID, es.env.ID, kind) == 0 {
			continue
		}
		gr := toGrant(r)
		s := fmt.Sprintf("%s: %s on %s", who, gr.Role, grantPlaceOf(gr))
		if len(gr.Kinds) > 0 {
			s += " (" + strings.Join(gr.Kinds, ", ") + ")"
		}
		out = append(out, s)
	}
	return out, nil
}

// DataGrants lists the org's grants that give access to databases' data,
// with whom each is for, groups' first: what Settings › Data access shows
// and changes. Four queries. The list covers the whole org, so a token
// limited to a project or an environment can't read it.
func (c *Core) DataGrants(ctx context.Context, a Actor) ([]apitypes.DataGrant, error) {
	if err := a.requireUnlimited(apitypes.ScopeAdmin, "reading groups"); err != nil {
		return nil, err
	}
	rows, err := c.store.ListOrgGrants(ctx, store.ListOrgGrantsParams{OrgID: a.OrgID, Now: ptr(now().Unix())})
	if err != nil {
		return nil, err
	}
	groups, err := c.store.ListGroups(ctx, a.OrgID)
	if err != nil {
		return nil, err
	}
	members, err := c.store.ListOrgMembers(ctx, store.ListOrgMembersParams{Now: now(), OrgID: a.OrgID})
	if err != nil {
		return nil, err
	}
	tokens, err := c.store.ListOrgAgentTokens(ctx, &a.OrgID)
	if err != nil {
		return nil, err
	}
	// holder is whom a grant is for: a group, a person or a token.
	type holder struct {
		kind string
		id   int64
	}
	names := map[holder]string{}
	for _, g := range groups {
		names[holder{"group", g.ID}] = g.Name
	}
	for _, m := range members {
		names[holder{"person", m.User.ID}] = m.User.Email
	}
	for _, t := range tokens {
		names[holder{"token", t.ID}] = t.Name
	}
	out := []apitypes.DataGrant{}
	for _, r := range rows {
		perms, ok := grantPerms(r.Role, r.CustomParts)
		if !ok || perms&dataPerms == 0 {
			continue
		}
		var key holder
		switch {
		case r.GroupID != nil:
			key = holder{"group", *r.GroupID}
		case r.UserID != nil:
			key = holder{"person", *r.UserID}
		case r.TokenID != nil:
			key = holder{"token", *r.TokenID}
		}
		name, ok := names[key]
		if !ok {
			continue // a revoked token's, or a member's who left
		}
		out = append(out, apitypes.DataGrant{
			Grant: toGrant(r), Holder: name, HolderKind: key.kind,
			Level: levelOf(perms), Sensitive: perms.has(PermDataSensitive), Approve: perms.has(PermDataApprove),
		})
	}
	kindRank := map[string]int{"group": 0, "person": 1, "token": 2}
	slices.SortStableFunc(out, func(x, y apitypes.DataGrant) int {
		return cmp.Or(cmp.Compare(kindRank[x.HolderKind], kindRank[y.HolderKind]), strings.Compare(x.Holder, y.Holder))
	})
	return out, nil
}
