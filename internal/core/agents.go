package core

import (
	"slices"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Personal agents (ADR 0080, phase 6): a person's `dock login` tokens act
// for them, with their access as it is now, capped by their agent
// setting (per area role and environment kind: a level, or off, and
// whether to ask them first) and by the agent's own narrowing, which can
// only take more away. Without a setting an agent uses everything its
// person has but approving, as `dock login` always did.

const (
	agentAll = "all"
	agentOff = "off"
)

var agentKinds = [3]uint8{kindProduction, kindOther, kindPreviews}

func kindIndex(k uint8) int {
	return slices.Index(agentKinds[:], k)
}

func agentAreas() []areaRole {
	return slices.DeleteFunc(slices.Clone(areaRoles), func(r areaRole) bool { return r.key == "full" })
}

func levelPerms(r areaRole, level string) Perms {
	var s Perms
	for _, l := range r.levels {
		s |= l.adds
		if level != agentAll && l.name == level {
			return s
		}
	}
	if level == agentAll {
		return s
	}
	return 0
}

func levelRank(r areaRole, level string) int {
	switch level {
	case agentOff:
		return 0
	case agentAll:
		return len(r.levels) + 1
	}
	return slices.IndexFunc(r.levels, func(l roleLevel) bool { return l.name == level }) + 1
}

var askAreas = map[string]bool{"deploy": true, "variables": true, "logs": true, "domains": true, "analytics": true, "projects": true}

func checkAsk(s apitypes.AgentSetting) error {
	if s.Ask && !askAreas[s.Area] {
		return invalid("%s can't ask first: asking is for changes inside an environment (deploy, variables, logs, domains, analytics, projects). Lower its level instead; off keeps agents from it", s.Area)
	}
	return nil
}

func agentDefault(area string) string {
	if area == "approver" {
		return agentOff
	}
	return agentAll
}

type agentCap struct {
	use, ask, ruleAsk [3]Perms
}

func capOf(settings []store.AgentSetting, rules []store.AgentRule, personal bool) agentCap {
	var c agentCap
	var dataBelowFull [3]bool
	for _, r := range agentAreas() {
		for i, k := range agentKinds {
			level, ask, ruleAsk := agentAll, false, false
			if personal {
				level = agentDefault(r.key)
			}
			lower := func(l string) {
				if levelRank(r, l) < levelRank(r, level) {
					level = l
				}
			}
			for _, row := range settings {
				if row.Area == r.key && uint8(row.Kind) == k {
					if row.TokenID == nil {
						level = row.Level
					}
					ask = ask || row.Ask && askAreas[r.key]
				}
			}
			for _, row := range settings {
				if row.Area == r.key && uint8(row.Kind) == k && row.TokenID != nil {
					lower(row.Level)
				}
			}
			for _, row := range rules {
				if row.Area == r.key && uint8(row.Kind) == k {
					lower(row.Level)
					ruleAsk = row.Ask && askAreas[r.key]
				}
			}
			held := levelPerms(r, level)
			c.use[i] |= held
			if r.key == "data" && level != agentAll && level != "full" {
				dataBelowFull[i] = true
			}
			if ask {
				c.ask[i] |= held &^ readPerms()
			}
			if ruleAsk {
				c.ruleAsk[i] |= held &^ readPerms()
			}
		}
	}
	for i, below := range dataBelowFull {
		if below {

			c.use[i] &^= permsOf(PermDataSensitive)
		}
	}
	return c
}

func readPerms() Perms {
	var s Perms
	for p := range permCount {
		if permTable[p].read {
			s |= 1 << p
		}
	}
	return s
}

func envPerms() Perms {
	var s Perms
	for p := range permCount {
		if permTable[p].level == PermEnv {
			s |= 1 << p
		}
	}
	return s
}

func (c agentCap) capEntries(entries []grantEntry) []grantEntry {
	every := c.use[0] & c.use[1] & c.use[2]
	env := envPerms()
	out := make([]grantEntry, 0, len(entries)*2)
	for _, g := range entries {
		if p := g.perms &^ env & every; p != 0 {
			out = append(out, grantEntry{project: g.project, env: g.env, kinds: g.kinds, perms: p})
		}
		for i, k := range agentKinds {
			if g.kinds&k == 0 {
				continue
			}
			if p := g.perms & env & c.use[i]; p != 0 {
				out = append(out, grantEntry{project: g.project, env: g.env, kinds: k, perms: p})
			}
		}
	}
	return out
}

func (a Actor) isPersonalAgent() bool {
	return a.Kind == "token" && a.UserID != 0 && !a.platformOnly && !a.approver
}

func (a Actor) asksOwner(need apitypes.Scope, action string, e store.Environment) bool {
	return a.agent != nil && a.ownerApproved != e.ID && a.asks(a.agent.ask, need, action, e)
}

func (a Actor) asksApprover(need apitypes.Scope, action string, e store.Environment) bool {
	return a.agent != nil && a.asks(a.agent.ruleAsk, need, action, e)
}

func (a Actor) asks(set [3]Perms, need apitypes.Scope, action string, e store.Environment) bool {

	if !a.hasGrants || set == ([3]Perms{}) || a.granted == e.ID {
		return false
	}
	p, ok := permFor(actionKey{need, action})
	i := kindIndex(envKind(e))
	return ok && i >= 0 && set[i].has(p)
}

func everyKind(entries []grantEntry) Perms {
	var per [3]Perms
	for _, g := range entries {
		if g.project != 0 || g.env != 0 {
			continue
		}
		for i, k := range agentKinds {
			if g.kinds&k != 0 {
				per[i] |= g.perms
			}
		}
	}
	return per[0] & per[1] & per[2]
}
