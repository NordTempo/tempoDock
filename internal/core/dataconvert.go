package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// The data access policy's conversion into grants (ADR 0115). Before it,
// an org's data access was a policy: a level and sensitive-column
// visibility per subject (role read, role deploy, tokens) and environment
// kind, set at the org's default, a project or an environment, the most
// specific winning, under the platform's default and ceiling, with
// tokens' own overrides. On the first start with ADR 0115 every org that
// had one gets it as grants once: its Viewers and Developers groups, and
// each org agent the policy gave anything, are granted Data panel roles
// that give every environment what the policy gave it.
//
// Grants only add, so a rule that gave less than a wider one becomes
// grants on each of its neighbours instead of one wide grant: nobody
// gains or loses access, and the summary in the audit log says what
// projects made later get. Grants that named a Data panel role before,
// and custom roles' Data panel parts, gave nothing; they would start
// giving access now, so they are removed and named in the summary.

// convertDataPolicies converts every org still holding a policy, each in
// one transaction, and records what it did in the org's audit log.
// Starting again finds nothing to do.
func (c *Core) convertDataPolicies(ctx context.Context) error {
	orgs, err := c.store.ListOrgsDataPolicyPending(ctx)
	if err != nil || len(orgs) == 0 {
		return err
	}
	platform, err := c.store.ListPlatformDataPolicy(ctx)
	if err != nil {
		return err
	}
	for _, orgID := range orgs {
		// The audit event is written with the grants, so a conversion is
		// never without its record, and a failure leaves the org pending
		// for the next start. Nothing listens for events yet at start.
		err := c.store.Tx(ctx, func(q *store.Queries) error {
			done, err := convertOrgData(ctx, q, orgID, platform)
			if err != nil {
				return err
			}
			if len(done) > 0 {
				if _, err := q.AddAuditEvent(ctx, store.AddAuditEventParams{
					OrgID: &orgID, Actor: System.Name, ActorKind: System.Kind, Action: apitypes.AuditDataPolicy, Target: "data access",
					Summary: "data access moved from the data access policy into groups and grants: " + strings.Join(done, "; "), CreatedAt: now(),
				}); err != nil {
					return err
				}
			}
			return q.SetOrgDataPolicyConverted(ctx, orgID)
		})
		if err != nil {
			return fmt.Errorf("org %d: %w", orgID, err)
		}
	}
	return nil
}

// convEnv is an environment the conversion gives access in.
type convEnv struct {
	id, project int64
	// kind is the policy's environment kind (production, non_production),
	// bit the grants' (envKind).
	kind string
	bit  uint8
}

// kindClass is one of the policy's environment kinds as grant kinds.
type kindClass struct {
	kind  string
	kinds uint8
}

// kindClasses are the policy's two kinds: production, and everything else
// (other environments and previews).
var kindClasses = [2]kindClass{
	{string(apitypes.KindProduction), kindProduction},
	{string(apitypes.KindNonProduction), kindOther | kindPreviews},
}

// policyLevels ranks the policy's levels; a level's role is
// "data:"+level.
var policyLevels = [...]apitypes.DataLevel{apitypes.LevelNone, apitypes.LevelSchema, apitypes.LevelRead, apitypes.LevelPropose, apitypes.LevelWrite}

// levelRankOf is a policy level's rank in policyLevels (0 for none or an
// unknown one).
func levelRankOf(l string) int {
	return max(0, slices.Index(policyLevels[:], apitypes.DataLevel(l)))
}

// cell is what the policy gives one subject somewhere: a level rank and
// whether sensitive columns are visible.
type cell struct {
	level   int
	visible bool
}

// lower is the lesser of two cells.
func (c cell) lower(o cell) cell {
	return cell{min(c.level, o.level), c.visible && o.visible}
}

// orgPolicy is an org's policy as the conversion reads it.
type orgPolicy struct {
	rules    []store.DataPolicyRule
	platform []store.PlatformDataPolicy
}

// at resolves subject's rule for kind in an environment (env 0: a
// project's own rule; project 0 too: the org's default), the most specific
// winning, then the platform's default, then Dock's built-in one (deploy
// reads outside production). The platform's ceiling is applied by
// ceiling.
func (p orgPolicy) at(subject, kind string, project, env int64) cell {
	best, rank := cell{}, -1
	if subject == "role:deploy" && kind == string(apitypes.KindNonProduction) {
		best = cell{level: levelRankOf("read")}
	}
	for _, r := range p.platform {
		if r.Rule == "default" && r.Subject == subject && r.Kind == kind {
			best, rank = cell{levelRankOf(r.Level), r.Sensitive == "visible"}, 0
		}
	}
	for _, r := range p.rules {
		if r.Subject != subject || r.Kind != kind {
			continue
		}
		var k int
		switch {
		case r.EnvironmentID != nil && *r.EnvironmentID == env && env != 0:
			k = 3
		case r.EnvironmentID == nil && r.ProjectID != nil && *r.ProjectID == project && project != 0:
			k = 2
		case r.EnvironmentID == nil && r.ProjectID == nil:
			k = 1
		default:
			continue
		}
		if k > rank {
			best, rank = cell{levelRankOf(r.Level), r.Sensitive == "visible"}, k
		}
	}
	return best
}

// ceiling caps a cell at the platform's ceiling for subject and kind.
func (p orgPolicy) ceiling(c cell, subject, kind string) cell {
	for _, r := range p.platform {
		if r.Rule == "ceiling" && r.Subject == subject && r.Kind == kind {
			c = c.lower(cell{levelRankOf(r.Level), r.Sensitive == "visible"})
		}
	}
	return c
}

// planned is one grant the conversion makes: a Data panel level rank (or
// 1 for sensitive columns) at a place.
type planned struct {
	project, env int64
	value        int
}

// planGrants lays out grants that give each environment exactly what want
// says, where grants only add: one at the root (the org, a project or an
// environment) for the lowest that anything under it wants, rootWant
// unless something wants less; with the org as the root one per project
// for the lowest its environments and its own rule (projectWant) want,
// where that's more; and one per environment that wants more still.
// It also returns the root's grant: what places made later get.
func planGrants(envs []convEnv, rootProject, rootEnv int64, rootWant int, projectWant func(int64) int, want func(convEnv) int) ([]planned, int) {
	base := rootWant
	for _, e := range envs {
		base = min(base, want(e))
	}
	var out []planned
	if base > 0 {
		out = append(out, planned{rootProject, rootEnv, base})
	}
	if rootEnv != 0 {
		return out, base
	}
	for i := 0; i < len(envs); {
		j := i
		for j < len(envs) && envs[j].project == envs[i].project {
			j++
		}
		inProject, pBase := envs[i:j], base
		if rootProject == 0 {
			m := projectWant(envs[i].project)
			for _, e := range inProject {
				m = min(m, want(e))
			}
			if m > base {
				out = append(out, planned{envs[i].project, 0, m})
				pBase = m
			}
		}
		for _, e := range inProject {
			if w := want(e); w > pBase {
				out = append(out, planned{e.project, e.id, w})
			}
		}
		i = j
	}
	return out, base
}

// convertOrgData converts one org's policy in q's transaction and says
// what it did, for the audit log.
func convertOrgData(ctx context.Context, q *store.Queries, orgID int64, platform []store.PlatformDataPolicy) ([]string, error) {
	var done []string
	removed, err := removeInertData(ctx, q, orgID)
	if err != nil {
		return nil, err
	}
	done = append(done, removed...)
	rules, err := q.ListOrgDataPolicyRules(ctx, orgID)
	if err != nil {
		return nil, err
	}
	pol := orgPolicy{rules: rules, platform: platform}
	rows, err := q.ListOrgEnvironments(ctx, orgID)
	if err != nil {
		return nil, err
	}
	envs := make([]convEnv, len(rows))
	for i, e := range rows {
		envs[i] = convEnv{id: e.ID, project: e.ProjectID, kind: e.Kind, bit: envKind(store.Environment{Kind: e.Kind, Preview: e.Preview})}
	}
	names := placeNames(rows)

	// People: Developers follow role:deploy, Viewers role:read.
	for _, s := range []struct{ key, subject string }{{"developers", "role:deploy"}, {"viewers", "role:read"}} {
		g, err := q.GetSeededGroup(ctx, store.GetSeededGroupParams{OrgID: orgID, Seeded: &s.key})
		if store.IsNotFound(err) {
			done = append(done, fmt.Sprintf("the policy's rules for %s went nowhere: the org removed the group they belonged to", s.subject))
			continue
		}
		if err != nil {
			return nil, err
		}
		subj := s.subject
		cellAt := func(kind string, project, env int64) cell {
			return pol.ceiling(pol.at(subj, kind, project, env), subj, kind)
		}
		made, err := grantPlan(ctx, q, orgID, envs, 0, 0, cellAt, names, store.CreateGrantParams{OrgID: orgID, GroupID: &g.ID})
		if err != nil {
			return nil, err
		}
		for _, m := range made {
			done = append(done, g.Name+": "+m)
		}
	}

	// Org agents: their own override, or the tokens rule, no more than
	// people of their scope get, under the platform's ceiling for tokens.
	tokens, err := q.ListOrgAgentTokens(ctx, &orgID)
	if err != nil {
		return nil, err
	}
	for _, t := range tokens {
		scope, err := tokenScopeNow(ctx, q, t)
		if err != nil {
			return nil, err
		}
		if scope == apitypes.ScopeAdmin {
			continue // Full access already gives it everything
		}
		subject := "role:read"
		if scope == apitypes.ScopeDeploy {
			subject = "role:deploy"
		}
		cellAt := func(kind string, project, env int64) cell {
			own := pol.at("tokens", kind, project, env)
			if t.DataProduction != nil || t.DataNonProduction != nil || t.DataSensitive != nil {
				level := t.DataNonProduction
				if kind == string(apitypes.KindProduction) {
					level = t.DataProduction
				}
				own = cell{levelRankOf(deref(level)), deref(t.DataSensitive) == "visible"}
			}
			return pol.ceiling(own.lower(pol.at(subject, kind, project, env)), "tokens", kind)
		}
		var mine []convEnv
		for _, e := range envs {
			if (t.ProjectID == nil || *t.ProjectID == e.project) && (t.EnvironmentID == nil || *t.EnvironmentID == e.id) {
				mine = append(mine, e)
			}
		}
		made, err := grantPlan(ctx, q, orgID, mine, deref(t.ProjectID), deref(t.EnvironmentID), cellAt, names, store.CreateGrantParams{OrgID: orgID, TokenID: &t.ID})
		if err != nil {
			return nil, err
		}
		if len(made) > 0 {
			if err := q.SetTokenOwnGrants(ctx, t.ID); err != nil {
				return nil, err
			}
		}
		for _, m := range made {
			done = append(done, "token "+t.Name+": "+m)
		}
	}
	return done, nil
}

// grantPlan plans and makes the grants that give envs what cellAt says,
// per environment kind: a Data panel level and Sensitive columns where
// they are visible. who says whom (OrgID and GroupID or TokenID). It
// returns each grant in words.
func grantPlan(ctx context.Context, q *store.Queries, orgID int64, envs []convEnv, rootProject, rootEnv int64,
	cellAt func(kind string, project, env int64) cell, names map[[2]int64]string, who store.CreateGrantParams,
) ([]string, error) {
	var made []string
	for _, kc := range kindClasses {
		var in []convEnv
		for _, e := range envs {
			if e.bit&kc.kinds != 0 {
				in = append(in, e)
			}
		}
		if rootEnv != 0 && len(in) == 0 {
			continue // an environment of the other kind
		}
		// What is wanted at a place: the rule there, sensitive columns
		// visible only where rows can be read.
		at := func(project, env int64, kind string) cell {
			c := cellAt(kind, project, env)
			c.visible = c.visible && c.level >= levelRankOf("read")
			return c
		}
		root := at(rootProject, rootEnv, kc.kind)
		levels, levelBase := planGrants(in, rootProject, rootEnv, root.level,
			func(p int64) int { return at(p, 0, kc.kind).level },
			func(e convEnv) int { return at(e.project, e.id, e.kind).level })
		vis := func(c cell) int {
			if c.visible {
				return 1
			}
			return 0
		}
		sensitive, sensitiveBase := planGrants(in, rootProject, rootEnv, vis(root),
			func(p int64) int { return vis(at(p, 0, kc.kind)) },
			func(e convEnv) int { return vis(at(e.project, e.id, e.kind)) })
		for _, set := range []struct {
			plans []planned
			role  func(int) string
		}{
			{levels, func(v int) string { return "data:" + string(policyLevels[v]) }},
			{sensitive, func(int) string { return "sensitive" }},
		} {
			for _, p := range set.plans {
				g := who
				g.Role, g.Kinds, g.Via, g.GrantedBy = set.role(p.value), int64(kc.kinds), ptr("data policy"), "system"
				if p.project != 0 {
					g.ProjectID = &p.project
				}
				if p.env != 0 {
					g.EnvironmentID = &p.env
				}
				if _, err := q.CreateGrant(ctx, g); err != nil {
					return nil, err
				}
				made = append(made, fmt.Sprintf("%s on %s (%s)", g.Role, names[[2]int64{p.project, p.env}], strings.Join(grantKindNames(kc.kinds), ", ")))
			}
		}
		// A rule that gave less somewhere lowered the wide grant: say what
		// places made later get, which the policy's wider rule gave them.
		where, kind := "projects", strings.ReplaceAll(kc.kind, "_", "-")
		if rootProject != 0 {
			where = "environments"
		}
		if levelBase < root.level {
			made = append(made, fmt.Sprintf("%s made later get %s in %s environments, not %s: a rule gave less somewhere, and a grant can only add", where, policyLevels[levelBase], kind, policyLevels[root.level]))
		} else if sensitiveBase < vis(root) {
			made = append(made, fmt.Sprintf("%s made later see sensitive columns masked in %s environments: a rule masked them somewhere, and a grant can only add", where, kind))
		}
	}
	return made, nil
}

// placeNames names the org, its projects and its environments by
// [project, environment] ID, for the summary.
func placeNames(rows []store.ListOrgEnvironmentsRow) map[[2]int64]string {
	names := map[[2]int64]string{{0, 0}: "the org"}
	for _, e := range rows {
		names[[2]int64{e.ProjectID, 0}] = e.ProjectName
		names[[2]int64{e.ProjectID, e.ID}] = e.ProjectName + "/" + e.Name
	}
	return names
}

// tokenScopeNow is the scope an org token acts with: its scope column, or
// once an admin changed its grants what they amount to at its limit
// (ownScope).
func tokenScopeNow(ctx context.Context, q *store.Queries, t store.Token) (apitypes.Scope, error) {
	if !t.OwnGrants {
		return apitypes.Scope(t.Scope), nil
	}
	rows, err := q.ListTokenGrants(ctx, store.ListTokenGrantsParams{TokenID: &t.ID, Now: ptr(now().Unix())})
	if err != nil {
		return "", err
	}
	entries := make([]grantEntry, 0, len(rows))
	for _, r := range rows {
		if perms, ok := grantPerms(r.Role, r.Parts); ok {
			entries = append(entries, grantEntry{project: deref(r.ProjectID), env: deref(r.EnvironmentID), kinds: uint8(r.Kinds), perms: perms})
		}
	}
	reach := uint8(allKinds)
	if t.EnvironmentID != nil {
		e, err := q.GetEnvironment(ctx, *t.EnvironmentID)
		if err != nil {
			return "", err
		}
		reach = envKind(e)
	}
	return ownScope(entries, deref(t.ProjectID), deref(t.EnvironmentID), reach), nil
}

// isDataPart reports whether a built-in role or permission name is the
// Data panel's.
func isDataPart(name string) bool {
	return strings.HasPrefix(name, "data:") || strings.HasPrefix(name, "data.") || name == "sensitive"
}

// removeInertData removes what named the Data panel before ADR 0115,
// when it gave nothing: grants of a Data panel role, and the Data panel
// parts of custom roles. It says what it removed.
func removeInertData(ctx context.Context, q *store.Queries, orgID int64) ([]string, error) {
	var done []string
	grants, err := q.ListOrgGrants(ctx, store.ListOrgGrantsParams{OrgID: orgID, Now: ptr(now().Unix())})
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		if g.RoleID != nil || !isDataPart(g.Role) {
			continue
		}
		if err := q.DeleteGrant(ctx, store.DeleteGrantParams{ID: g.ID, OrgID: orgID}); err != nil {
			return nil, err
		}
		done = append(done, fmt.Sprintf("removed grant %d, %s on %s, which gave nothing before and would have given access now", g.ID, g.Role, grantPlaceOf(toGrant(g))))
	}
	roles, err := q.ListRoles(ctx, orgID)
	if err != nil {
		return nil, err
	}
	for _, r := range roles {
		parts := strings.Fields(r.Parts)
		kept := slices.DeleteFunc(slices.Clone(parts), isDataPart)
		if len(kept) == len(parts) {
			continue
		}
		if err := q.UpdateRole(ctx, store.UpdateRoleParams{Name: r.Name, Description: r.Description, Parts: strings.Join(kept, " "), ID: r.ID, OrgID: orgID}); err != nil {
			return nil, err
		}
		done = append(done, fmt.Sprintf("took %s out of role %s, which gave nothing before and would have given access now", strings.Join(slices.DeleteFunc(parts, func(p string) bool { return !isDataPart(p) }), ", "), r.Name))
	}
	return done, nil
}
