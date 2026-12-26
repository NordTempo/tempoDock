package core

import (
	"context"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/store"
)

// listServiceAudit returns one service's audit events: those targeting
// project/environment/service, also under the names it had before. The
// service doesn't have to exist anymore.
func (c *Core) listServiceAudit(ctx context.Context, a Actor, f AuditFilter) ([]apitypes.AuditEvent, error) {
	if f.Project == "" || f.Environment == "" {
		return nil, invalid("filtering the audit log by service needs its project and environment")
	}
	es, err := c.envFor(ctx, a, EnvRef{f.Project, f.Environment}, apitypes.ScopeRead, "reading the audit log")
	if err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	params := store.ListAuditEventsByTargetParams{MaxRows: int64(limit)}
	if f.Action != "" {
		params.ActionFrom, params.ActionTo = prefixRange(f.Action)
	}
	if f.Before > 0 {
		params.BeforeID = &f.Before
	}
	times, err := c.calledTimes(ctx, es, f.Service)
	if err != nil {
		return nil, err
	}
	out := []apitypes.AuditEvent{}
	for _, t := range times {
		params.ProjectID, params.EnvironmentID, params.Service, params.Since, params.Until = &t.es.project.ID, &t.es.env.ID, "/"+t.name, t.since, t.until
		got, err := c.store.ListAuditEventsByTarget(ctx, params)
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			e := apitypes.AuditEvent{
				ID: r.ID, Actor: r.Actor, ActorKind: r.ActorKind, Action: r.Action, Project: t.es.project.Name,
				Environment: t.es.env.Name, Target: r.Target, Summary: r.Summary, DetailID: r.DetailID, CreatedAt: r.CreatedAt,
			}
			if !a.canSee(t.es.project.OrgID, t.es.project.ID, t.es.env.ID) {
				e.Project, e.Environment, e.DetailID = "", "", nil
				place := strings.TrimSuffix(r.Target, "/"+t.name)
				e.Target, e.Summary = t.name, withoutPlace(strings.ReplaceAll(r.Summary, place, "another project"), t.es)
			}
			out = append(out, e)
		}
		if len(out) >= limit {
			out = out[:limit]
			break
		}
	}
	return out, nil
}

// withoutPlace is text for people who may not see es: without its name.
func withoutPlace(text string, es envScope) string {
	return strings.ReplaceAll(text, es.String(), "another project")
}

// prefixRange is the range [from, to) of the actions that start with
// prefix, which queries match instead of `LIKE prefix%` (that makes SQLite
// re-prepare the statement on every call). Actions are lower case, as LIKE
// matched case-insensitively.
func prefixRange(prefix string) (from, to *string) {
	f := strings.ToLower(prefix)
	b := []byte(f)
	b[len(b)-1]++
	t := string(b)
	return &f, &t
}
