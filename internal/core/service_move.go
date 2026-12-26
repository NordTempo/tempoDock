package core

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/NordTempo/tempoDock/internal/core/links"
	"github.com/NordTempo/tempoDock/internal/core/relconfig"
	"github.com/NordTempo/tempoDock/internal/store"
)

// Moving services to another project's environment on the same server (ADR
// 2026-12-25-services-move-between-projects).

// goingService is a service that moves and its name there. next is its
// first release there, 0 for the next one it gets.
type goingService struct {
	svc  store.Service
	name string
	next int64
}

// sameDatabases maps the connections of one environment to those another
// has to the same database, by name.
func sameDatabases(from, to []store.ListEnvironmentConnectionsRow) map[string]store.ListEnvironmentConnectionsRow {
	out := map[string]store.ListEnvironmentConnectionsRow{}
	for _, f := range from {
		for _, t := range to {
			if t.DatabaseConnection.DatabaseID == f.DatabaseConnection.DatabaseID {
				out[f.DatabaseConnection.Name] = t
			}
		}
	}
	return out
}

// carryOver hands services to another environment in q's transaction, with
// their variables, issues, sites and names. Their variables keep their
// values: each gets the shared ones it had as its own, a reference to one
// that goes along has its new name, and one to a service that stays becomes
// the value it had. So does a reference of one that stays to one that goes.
// Its caller refuses services with staged changes, and a database whose URL
// variable is of a service on the other side.
func (c *Core) carryOver(ctx context.Context, q *store.Queries, from, to envScope, going []goingService) error {
	ev, err := loadEnvVars(ctx, q, from, nil, nil)
	if err != nil {
		return err
	}
	was, err := c.envResolver(ev, false)
	if err != nil {
		return err
	}
	theirs, err := q.ListEnvironmentConnections(ctx, to.env.ID)
	if err != nil {
		return err
	}
	byID, names := map[int64]goingService{}, map[string]string{}
	for _, g := range going {
		byID[g.svc.ID], names[g.svc.Name] = g, g.name
	}
	for name, conn := range sameDatabases(ev.conns, theirs) {
		names[name] = conn.DatabaseConnection.Name
	}
	// literal is a reference's value, or the reference when it has none.
	literal := func(ref, scope, key string) string {
		if _, ok := was.vars[scope][key]; !ok {
			return ref
		}
		if v, err := was.value(scope, key); err == nil {
			return v
		}
		return ref
	}
	reading := map[string]bool{}
	var there func(val string) string
	there = func(val string) string {
		return links.Reference.ReplaceAllStringFunc(val, func(ref string) string {
			m := links.Reference.FindStringSubmatch(ref)
			scope, key := m[1], m[2]
			if name, ok := names[scope]; ok {
				return "${{" + name + "." + key + "}}"
			}
			raw, ok := was.vars[sharedScope][key]
			switch {
			case scope == orgScope:
				return ref
			case scope == sharedScope && ok && !reading[key]:
				reading[key] = true
				defer delete(reading, key)
				return there(raw)
			}
			return literal(ref, scope, key)
		})
	}

	if err := c.rewriteVariables(ctx, q, from, func(v store.Variable, val string) string {
		if v.ServiceID != nil {
			if _, goes := byID[*v.ServiceID]; goes {
				return val
			}
		}
		return links.Reference.ReplaceAllStringFunc(val, func(ref string) string {
			m := links.Reference.FindStringSubmatch(ref)
			if slices.ContainsFunc(going, func(g goingService) bool { return g.svc.Name == m[1] }) {
				return literal(ref, m[1], m[2])
			}
			return ref
		})
	}); err != nil {
		return err
	}

	has := map[int64]map[string]bool{}
	for _, v := range ev.vars {
		if v.ServiceID == nil {
			continue
		}
		g, goes := byID[*v.ServiceID]
		if !goes {
			continue
		}
		shared, isShared := was.vars[sharedScope][v.Key]
		if v.Value != nil || isShared {
			if has[g.svc.ID] == nil {
				has[g.svc.ID] = map[string]bool{}
			}
			has[g.svc.ID][v.Key] = true
		}
		handOver := func(sealed []byte) ([]byte, error) {
			val, err := c.openValue(sealed, variableAAD(from.env.ID, v.ServiceID, v.Key), v.Key)
			if err != nil || val == nil {
				return nil, err
			}
			next := ownAddress(g.svc, v.Key, there(*val), g.svc.Name, g.name)
			return c.box.Seal([]byte(next), variableAAD(to.env.ID, v.ServiceID, v.Key))
		}
		live, err := handOver(v.Value)
		if v.Value == nil && isShared {
			// Only staged as its own, so it runs with the shared one.
			live, err = c.box.Seal([]byte(there(shared)), variableAAD(to.env.ID, v.ServiceID, v.Key))
		}
		if err != nil {
			return err
		}
		staged, err := handOver(v.PendingValue)
		if err != nil {
			return err
		}
		if err := q.MoveVariable(ctx, store.MoveVariableParams{EnvironmentID: to.env.ID, Value: live, PendingValue: staged, ID: v.ID}); err != nil {
			return err
		}
	}
	for _, g := range going {
		for _, key := range slices.Sorted(maps.Keys(was.vars[sharedScope])) {
			if has[g.svc.ID][key] {
				continue
			}
			sealed, err := c.box.Seal([]byte(there(was.vars[sharedScope][key])), variableAAD(to.env.ID, &g.svc.ID, key))
			if err != nil {
				return err
			}
			if err := q.InsertLiveVariable(ctx, store.InsertLiveVariableParams{EnvironmentID: to.env.ID, ServiceID: &g.svc.ID, Key: key, Value: sealed, UpdatedAt: now()}); err != nil {
				return err
			}
		}
		svc, err := q.GetService(ctx, g.svc.ID)
		if err != nil {
			return err
		}
		// A shared variable is its own there.
		scope, key, ok := strings.Cut(svc.DatabaseUrlVariable, ".")
		if name, goes := names[scope]; ok && (goes || scope == sharedScope) {
			if goes {
				key = name + "." + key
			}
			if _, err := q.SetServiceDatabaseSettings(ctx, store.SetServiceDatabaseSettingsParams{Database: svc.Database, DatabaseUrlVariable: key, ID: svc.ID}); err != nil {
				return err
			}
		}
		if err := leavePlace(ctx, q, svcScope{from, g.svc}, g.next); err != nil {
			return err
		}
		err = q.SetServiceEnvironment(ctx, store.SetServiceEnvironmentParams{EnvironmentID: to.env.ID, Name: g.name, ID: g.svc.ID})
		if store.IsUnique(err) {
			return conflict("%s has a service %s already, archived or not; give %s another name there", to, g.name, g.svc.Name)
		}
		if err := errors.Join(err,
			q.MoveServiceErrorIssues(ctx, store.MoveServiceErrorIssuesParams{ProjectID: to.project.ID, EnvironmentID: to.env.ID, ServiceID: g.svc.ID}),
			q.MoveServiceVulnIgnores(ctx, store.MoveServiceVulnIgnoresParams{ToProjectID: to.project.ID, OrgID: from.project.OrgID, ProjectID: from.project.ID, ServiceID: g.svc.ID}),
			moveSites(ctx, q, to, g.svc.ID),
		); err != nil {
			return err
		}
	}
	return nil
}

// configThere is what g runs with in to, once it was carried over, from
// what it runs with now.
func (c *Core) configThere(ctx context.Context, q *store.Queries, to envScope, g goingService, active store.Release) (relconfig.Config, error) {
	was, err := c.openConfig(active)
	if err != nil {
		return was, err
	}
	svc, err := q.GetService(ctx, g.svc.ID)
	if err != nil {
		return was, err
	}
	cfg, err := c.resolveConfig(ctx, q, svcScope{to, svc}, was.Repo, c.liveVars(q, to))
	cfg.Published = cfg.Published || was.Published
	return cfg, err
}
