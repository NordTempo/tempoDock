package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core/oneline"
	"github.com/NordTempo/tempoDock/internal/core/outgoing"
	"github.com/NordTempo/tempoDock/internal/core/perms"
	"github.com/NordTempo/tempoDock/internal/core/redact"
	"github.com/NordTempo/tempoDock/internal/store"
)

// revealsAt reports whether a may see secret values in an environment
// (ADR 0080: variables.read_secret where they are). envID 0 asks for every
// environment of the project, projectID 0 for every one of the org (the
// org's variables reach them all); a grant somewhere else doesn't count.
// Actors grants don't decide reveal as admins did before, inside their
// token's limit.
func (a Actor) revealsAt(projectID, envID int64, kind uint8) bool {
	if !a.hasGrants {
		return a.require(apitypes.ScopeAdmin, "revealing secret values") == nil && a.limitCovers(projectID, envID)
	}
	for _, g := range a.grants {
		if !g.perms.Has(perms.VariablesReadSecret) {
			continue
		}
		every := g.kinds == uint8(perms.AllKinds)
		switch {
		case projectID == 0:
			if g.project == 0 && g.env == 0 && every {
				return true
			}
		case envID == 0:
			if (g.project == 0 || g.project == projectID) && g.env == 0 && every {
				return true
			}
		case modelAllows(g, perms.VariablesReadSecret, projectID, envID, kind):
			return true
		}
	}
	return false
}

func (a Actor) revealsIn(es envScope) bool {
	return a.revealsAt(es.project.ID, es.env.ID, perms.EnvKind(es.env))
}

// requireReveal checks a may reveal secret values at a place (revealsAt;
// es zero for the whole org) after a recent sign-in (ADR 0057).
func (a Actor) requireReveal(es envScope) error {
	if err := a.mayReveal(es, "revealing secret values"); err != nil {
		return err
	}
	return a.requireRecent("revealing secret values")
}

func (a Actor) mayReveal(es envScope, action string) error {
	ok := a.revealsAt(0, 0, 0)
	if es.env.ID != 0 {
		ok = a.revealsIn(es)
	}
	switch {
	case ok:
		return nil
	case !a.hasGrants && es.env.ID != 0:
		return a.require(apitypes.ScopeAdmin, action)
	case !a.hasGrants && a.limited():

		return a.refuseLimit(apitypes.ScopeAdmin, action, "", fmt.Sprintf("%s is limited to %s; %s of the organization requires an unlimited admin token", a, a.limitName(), action))
	case !a.hasGrants:
		return a.require(apitypes.ScopeAdmin, action)
	case es.env.ID != 0:
		return a.refuseGrant(apitypes.ScopeAdmin, "revealing secret values", es.String())
	}
	return a.refuseGrant(apitypes.ScopeAdmin, "revealing secret values", a.orgName())
}

// logRedactor masks rel's values in what a reads of it, or nothing when a may
// reveal them: those of a release with another project's values, nobody. It
// fails when rel's service isn't in es any more, where a may not read it.
func (c *Core) logRedactor(ctx context.Context, a Actor, es envScope, rel store.Release) (*redact.Redactor, error) {
	if err := c.inPlace(ctx, es, rel.ServiceID); err != nil {
		return nil, err
	}
	if a.revealsIn(es) && !rel.ValuesElsewhere {
		return nil, nil
	}
	return c.releaseRedactor(rel)
}

func (c *Core) releaseRedactor(rel store.Release) (*redact.Redactor, error) {
	cfg, err := c.openConfig(rel)
	if err != nil {
		return nil, err
	}
	return newRedactor(cfg.Env), nil
}

func (c *Core) shownCommand(rel store.Release, cmd string, limit int) string {
	red, err := c.releaseRedactor(rel)
	if err != nil {
		c.log.Warn("mask a command", "release", rel.ID, "err", err)
		return "(command not shown)"
	}
	if masked, ok := red.Line(cmd); ok {
		cmd = masked
	}
	return oneline.Clean(cmd, limit)
}

// newRedactor masks the values of a service's variables, not those the
// platform sets (validKey).
func newRedactor(env map[string]string) *redact.Redactor {
	return redact.New(secretValues(nil, env))
}

func secretValues(values []string, env map[string]string) []string {
	for k, v := range env {
		if validKey(k) == nil {
			values = append(values, v)
		}
	}
	return values
}

// hostMask masks variables' values in a host a service calls, which is in
// lower case.
func hostMask(values []string) func(host string) string {
	lower := make([]string, len(values))
	for i, v := range values {
		lower[i] = strings.ToLower(v)
	}
	red := redact.New(lower)
	return func(host string) string { host, _ = red.Line(host); return host }
}

// keptValues are the variables of every release whose outgoing requests
// may still be stored: the live one's alone leave out a secret changed
// since. With elsewhere, only of those with another project's values.
func (c *Core) keptValues(ctx context.Context, serviceID int64, now time.Time, elsewhere bool) ([]string, error) {
	first, err := c.store.ServingReleaseAt(ctx, store.ServingReleaseAtParams{ServiceID: serviceID, At: new(now.Add(-outgoing.Keep).UTC())})
	if err != nil && !store.IsNotFound(err) {
		return nil, err
	}
	rels, err := c.store.ListReleasesSince(ctx, store.ListReleasesSinceParams{ServiceID: serviceID, Number: first - 1})
	if err != nil {
		return nil, err
	}
	var values []string
	for _, rel := range rels {
		if elsewhere && !rel.ValuesElsewhere {
			continue
		}
		cfg, err := c.openConfig(rel)
		if err != nil {
			return nil, err
		}
		values = secretValues(values, cfg.Env)
	}
	slices.Sort(values)
	return slices.Compact(values), nil
}

func (c *Core) publishBuildLog(ss svcScope, red *redact.Redactor, l apitypes.BuildLogLine) {
	masked, ok := red.Line(l.Text)
	if !ok {
		c.publish(ss, apitypes.Event{Type: apitypes.EventBuildLog, BuildLog: &l})
		return
	}
	raw := l
	c.publishTo(ss, apitypes.Event{Type: apitypes.EventBuildLog, BuildLog: &raw}, secretsRevealed)
	l.Text = masked
	c.publishTo(ss, apitypes.Event{Type: apitypes.EventBuildLog, BuildLog: &l}, secretsMasked)
}
