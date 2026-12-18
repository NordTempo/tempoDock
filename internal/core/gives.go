package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Nobody gives more than they hold (ADR 0080): granting a role, putting
// someone in a group, changing a member's role, inviting with one,
// minting a token or widening a custom role needs the caller to hold
// every permission it gives, at least as widely as it reaches. So
// managing members (members.manage) is not a way to Full access.

func (a Actor) covers(ps perms.Set, project, env int64, kinds uint8) bool {
	if !a.hasGrants {
		return a.limitCovers(project, env) && (rank(a.Scope) >= rank(apitypes.ScopeAdmin) || ps&^perms.OfScope(a.Scope) == 0)
	}
	return entriesCover(a.grants, ps, project, env, kinds)
}

func entriesCover(grants []grantEntry, ps perms.Set, project, env int64, kinds uint8) bool {
	for p := range perms.Count {
		if !ps.Has(p) {
			continue
		}
		held := false
		for _, g := range grants {
			if g.perms.Has(p) && (g.project == 0 || project != 0 && g.project == project) &&
				(g.env == 0 || env != 0 && g.env == env) && g.kinds&kinds == kinds {
				held = true
				break
			}
		}
		if !held {
			return false
		}
	}
	return true
}

func (a Actor) mustAsk(ps perms.Set, kinds uint8) perms.Set {
	if a.agent == nil || !a.hasGrants {
		return 0
	}
	var out perms.Set
	for i, k := range agentKinds {
		if kinds&k != 0 {
			out |= ps & (a.agent.ask[i] | a.agent.ruleAsk[i])
		}
	}
	return out
}

func (a Actor) mayGive(ps perms.Set, project, env int64, kinds uint8, what, place string) error {
	if asks := a.mustAsk(ps, kinds); asks != 0 {

		var names []string
		for p := range perms.Count {
			if asks.Has(p) {
				names = append(names, p.String())
			}
		}
		return a.refuse(apitypes.Refusal{
			DecidedBy: apitypes.RefusedPerson, Action: "giving " + what, Need: "person", Place: place,
			Reason: fmt.Sprintf("%s can't give %s on %s: it asks first before it uses %s there, and what it gave wouldn't ask", a, what, place, strings.Join(names, ", ")),
			Fix:    "a person gives it from a signed-in session in the web UI",
		})
	}
	if a.covers(ps, project, env, kinds) {
		return nil
	}
	var missing []string
	for p := range perms.Count {
		if ps.Has(p) && !a.covers(1<<p, project, env, kinds) {
			missing = append(missing, p.String())
		}
	}
	return a.refuse(apitypes.Refusal{
		DecidedBy: apitypes.RefusedGrants, Action: "giving " + what, Need: strings.Join(missing, " "), Place: place,
		Reason: fmt.Sprintf("%s can't give %s on %s: it holds less there (%s); nobody gives more than they hold", a, what, place, strings.Join(missing, ", ")),
		Fix:    "someone who holds it there gives it, like a member of Admins",
	})
}

func (c *Core) mayGiveGroup(ctx context.Context, a Actor, g store.Group) error {
	return c.mayGiveGrants(ctx, a, "group "+g.Name, inGroup(g.ID))
}

func (c *Core) mayTakeGroup(ctx context.Context, a Actor, g store.Group) error {
	return c.mayGiveGrants(ctx, a, "group "+g.Name+" (taking it away)", inGroup(g.ID))
}

func inGroup(id int64) func(store.ListOrgGrantsRow) bool {
	return func(gr store.ListOrgGrantsRow) bool { return gr.GroupID != nil && *gr.GroupID == id }
}

func (c *Core) mayTakeMember(ctx context.Context, a Actor, u store.User) error {
	members, err := c.store.ListGroupMembers(ctx, a.OrgID)
	if err != nil {
		return err
	}
	in := map[int64]bool{}
	for _, m := range members {
		if m.UserID == u.ID {
			in[m.GroupID] = true
		}
	}
	return c.mayGiveGrants(ctx, a, "what "+u.Email+" holds (removing them takes it away)", func(gr store.ListOrgGrantsRow) bool {
		return gr.UserID != nil && *gr.UserID == u.ID || gr.GroupID != nil && in[*gr.GroupID]
	})
}

func (c *Core) roleGive(ctx context.Context, a Actor, role apitypes.Scope, take bool) error {
	what := "role " + string(role)
	if take {
		what += " (taking it away)"
	}
	for _, sg := range perms.SeededGroups {
		if sg.Role != role {
			continue
		}
		g, err := c.store.GetSeededGroup(ctx, store.GetSeededGroupParams{OrgID: a.OrgID, Seeded: &sg.Key})
		if err == nil {
			return c.mayGiveGrants(ctx, a, what, inGroup(g.ID))
		}
		if !store.IsNotFound(err) {
			return err
		}
	}
	return a.scopeGive(role, 0, 0, uint8(perms.AllKinds), what)
}

func (c *Core) mayGiveGrants(ctx context.Context, a Actor, what string, pick func(store.ListOrgGrantsRow) bool) error {
	grants, err := c.store.ListOrgGrants(ctx, store.ListOrgGrantsParams{OrgID: a.OrgID, Now: new(now().Unix())})
	if err != nil {
		return err
	}
	for _, gr := range grants {
		if !pick(gr) {
			continue
		}
		ps, ok := perms.OfGrant(gr.Role, gr.CustomParts)
		if !ok {
			continue
		}
		kinds := uint8(gr.Kinds)
		if gr.EnvironmentID != nil {
			kind, err := c.envKindOf(ctx, a, *gr.EnvironmentID)
			if err != nil {
				return err
			}
			kinds = kind
		}
		place := grantPlaceOf(toGrant(gr))
		if err := a.mayGive(ps, deref(gr.ProjectID), deref(gr.EnvironmentID), kinds, what, place); err != nil {
			return err
		}
	}
	return nil
}

func (a Actor) scopeGive(s apitypes.Scope, project, env int64, kinds uint8, what string) error {
	ps := scopePerms(s)
	place := a.orgName()
	if project != 0 {
		place = "its project"
	}
	return a.mayGive(ps, project, env, kinds, what, place)
}

func grantPlaceOf(g apitypes.Grant) string {
	switch {
	case g.Environment != "":
		return g.Project + "/" + g.Environment
	case g.Project != "":
		return g.Project
	}
	return "the org"
}

func scopeRoles(s apitypes.Scope) []string {
	for _, g := range perms.SeededGroups {
		if g.Role == s {
			return g.Roles
		}
	}
	return nil
}

func scopePerms(s apitypes.Scope) perms.Set {
	var ps perms.Set
	for _, r := range scopeRoles(s) {
		p, _ := perms.Role(r)
		ps |= p
	}
	return ps
}
