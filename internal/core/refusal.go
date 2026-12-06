package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Refusals that explain themselves (ADR 0080). The checks in actor.go
// return them: a forbidden error whose message says why and what would
// allow it, with the same as data (apitypes.Refusal) for the CLI, MCP
// and the web UI. Explain adds who can change it.

func (a Actor) refuse(r apitypes.Refusal) error {
	r.Actor = a.String()
	if a.Kind != "system" {
		r.Has = a.Scope
	}
	if a.limited() {
		r.Limit = a.limitPlace()
	}
	msg := r.Reason
	if r.Fix != "" {
		msg += "; " + r.Fix
	}
	return &Error{Code: apitypes.CodeForbidden, Msg: msg, Refusal: &r}
}

func (a Actor) actsForPerson() bool {
	return a.Kind == "user" || (a.Kind == "token" && a.UserID != 0)
}

func (a Actor) orgName() string {
	if a.OrgSlug == "" {
		return "the organization"
	}
	return a.OrgSlug
}

func (a Actor) refuseScope(need apitypes.Scope, action string) error {
	r := apitypes.Refusal{Action: action, Need: string(need)}
	if a.actsForPerson() {
		r.DecidedBy = apitypes.RefusedRole
		r.Reason = fmt.Sprintf("%s has role %s in %s; %s requires %s", a, a.Scope, a.orgName(), action, need)
		r.Fix = fmt.Sprintf("an admin of %s can give you role %s in Settings › Members (`dock org member role %s %s`)", a.orgName(), need, a.who(), need)
		return a.refuse(r)
	}
	r.DecidedBy = apitypes.RefusedScope
	r.Reason = fmt.Sprintf("%s has scope %s; %s requires %s", a, a.Scope, action, need)
	r.Fix = fmt.Sprintf("a token's scope doesn't change: an admin of %s creates one with scope %s in Settings › Tokens (`dock token create <name> --scope %s`)", a.orgName(), need, need)
	return a.refuse(r)
}

func (a Actor) who() string {
	if a.Email != "" {
		return a.Email
	}
	return "<email>"
}

func (a Actor) refuseLimit(need apitypes.Scope, action, place, reason string) error {
	fix := fmt.Sprintf("an admin of %s creates an unlimited token in Settings › Tokens (`dock token create <name> --scope %s`)", a.orgName(), need)
	if project, env, ok := strings.Cut(place, "/"); place != "" {
		cmd := fmt.Sprintf("dock token create <name> --scope %s --project %s", need, project)
		if ok {
			cmd += " --environment " + env
		}
		fix = fmt.Sprintf("an admin of %s creates a token for it in Settings › Tokens (`%s`)", a.orgName(), cmd)
	}
	return a.refuse(apitypes.Refusal{
		DecidedBy: apitypes.RefusedLimit, Action: action, Need: string(need), Place: place,
		Reason: reason, Fix: fix,
	})
}

func (a Actor) limitPlace() string {
	if a.EnvironmentID != 0 {
		return a.ProjectName + "/" + a.EnvironmentName
	}
	return a.ProjectName
}

// Explain completes a refusal in err with who can change it: the org's
// admins, by name, for callers acting for a person (a person may ask
// them; a manual token's refusal goes to whoever runs it, who knows the
// org). Other errors come back as they are. It costs one query, only for
// refusals.
func (c *Core) Explain(ctx context.Context, a Actor, err error) error {
	ce, ok := errors.AsType[*Error](err)
	if !ok || ce.Refusal == nil || len(ce.Refusal.Ask) > 0 || !a.actsForPerson() || a.OrgID == 0 {
		return err
	}
	switch ce.Refusal.DecidedBy {
	case apitypes.RefusedRole, apitypes.RefusedScope, apitypes.RefusedLimit, apitypes.RefusedGrants:
	default:
		return err
	}
	admins, qerr := c.store.ListAdminNames(ctx, a.OrgID)
	if qerr != nil || len(admins) == 0 {
		return err
	}
	r := *ce.Refusal
	r.Ask = make([]string, len(admins))
	for i, ad := range admins {
		r.Ask[i] = ad.Email
		if ad.Name != "" {
			r.Ask[i] = ad.Name
		}
	}
	out := *ce
	out.Refusal = &r
	return &out
}
