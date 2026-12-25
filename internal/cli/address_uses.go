package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// staleUses lists what still runs with an old address of the service t,
// in every service of its environment.
func (g *globals) staleUses(ctx context.Context, s *session, t target) []apitypes.AddressUse {
	o, err := get[apitypes.ProjectOverview](ctx, s, t.projectPath()+"/overview")
	if err != nil {
		g.io.Warnf("Couldn't look for services that still run with an old address: %v", err)
		return nil
	}
	var out []apitypes.AddressUse
	for _, env := range o.Environments {
		if env.Environment.Name != t.Environment {
			continue
		}
		for _, so := range env.Services {
			for _, u := range so.AddressUses {
				if u.Stale && u.Of == t.Service {
					out = append(out, u)
				}
			}
		}
	}
	return out
}

// warnStale says which services still run with an old address of t's
// service, and how each gets the new one.
func (g *globals) warnStale(t target, uses []apitypes.AddressUse) {
	for len(uses) > 0 {
		name := uses[0].Service
		var own []apitypes.AddressUse
		for _, u := range uses {
			if u.Service == name {
				own = append(own, u)
			}
		}
		uses = slices.DeleteFunc(slices.Clone(uses), func(u apitypes.AddressUse) bool { return u.Service == name })
		g.io.Warnf("%s still runs with %s", name, oldAddress(own))
		at := target{t.Project, t.Environment, name}
		if own[0].Address == "" {
			g.io.Progressf("%s has no domain left, so the next deploy of %s fails. Add one with `dock domain add <host> %s`, or change the variable.", t.Service, name, t.flags())
			continue
		}
		g.io.Progressf("Give it %s, without a build: `dock redeploy %s`", own[0].Address, at.flags())
	}
}

func staleWords(t target, uses []apitypes.AddressUse) string {
	stale := slices.DeleteFunc(slices.Clone(uses), func(u apitypes.AddressUse) bool { return !u.Stale })
	if len(stale) == 0 {
		return ""
	}
	if i := slices.IndexFunc(stale, func(u apitypes.AddressUse) bool { return u.Address == "" }); i >= 0 {
		return fmt.Sprintf("still %s; %s has no domain left, so the next deploy fails", oldAddress(stale), stale[i].Of)
	}
	return fmt.Sprintf("still %s (`dock redeploy %s`)", oldAddress(stale), t.flags())
}

func oldAddress(uses []apitypes.AddressUse) string {
	keys := make([]string, len(uses))
	old := uses[0].Running
	for i, u := range uses {
		keys[i] = u.Variable
		if u.Running != old {
			old = ""
		}
	}
	if old == "" {
		old = "an old address"
	}
	return old + " in " + strings.Join(keys, ", ")
}
