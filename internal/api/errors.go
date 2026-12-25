package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

// Error issues (ADR 0062, "One place for errors"): the org's errors from
// its services' logs, Dock Analytics' frontend errors and 5xx spikes,
// grouped by fingerprint per service.

// ErrorPath addresses an error issue.
type ErrorPath struct {
	ID int64 `path:"id" doc:"Error issue ID"`
}

func registerErrors(s *Server, a huma.API) {
	tags := []string{"errors"}
	authed(s, a, huma.Operation{
		OperationID: "list-errors", Method: http.MethodGet, Path: Prefix + "/errors",
		Summary: "List error issues", Tags: tags,
		Description: "The organization's error issues: errors grouped by fingerprint per service, from its containers' logs, frontend errors Dock Analytics collected and 5xx spikes. New first, then regressed, then ongoing, each by last seen; the list holds the most recently seen ones. Facets count the open issues of every service in the environment filter (or every environment), whatever project and service are picked. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Project     string `query:"project" doc:"Only this project's issues"`
		Environment string `query:"environment" doc:"Only this environment's issues (of every project, without project); also filters the facets"`
		Service     string `query:"service" doc:"Only this service's issues; needs project and environment"`
		State       string `query:"state" enum:"open,resolved,all" default:"open" doc:"open: not resolved; resolved includes ignored ones"`
		Limit       int    `query:"limit" default:"200" minimum:"1" maximum:"500" doc:"How many issues at most"`
		Facets      bool   `query:"facets" default:"true" doc:"false leaves out the facets (null), which count the organization's every open issue: faster for a caller that shows only the issues"`
		Since       string `query:"since" doc:"seen (your seen time, or 24 hours ago without one), an RFC 3339 time or a duration like 24h: marks the issues that changed since then and adds the releases that went live since then"`
	}) (*out[apitypes.ErrorList], error) {
		f := core.ErrorFilter{Project: in.Project, Environment: in.Environment, Service: in.Service, State: in.State, Limit: in.Limit, SinceSeen: in.Since == "seen", NoFacets: !in.Facets}
		if !f.SinceSeen {
			since, err := parseSince(in.Since)
			if err != nil {
				return nil, err
			}
			f.Since = since
		}
		return reply(s.core.ListErrors(ctx, actor, f))
	})
	authed(s, a, huma.Operation{
		OperationID: "get-error-changes", Method: http.MethodGet, Path: Prefix + "/errors/changes",
		Summary: "Count what changed in the errors", Tags: tags,
		Description: "Your seen time on the Errors page, and how many open issues are new, came back or began to spike since then (since 24 hours ago if you never looked). Scope: read.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.ErrorChanges], error) {
		return reply(s.core.ErrorChanges(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "mark-errors-seen", Method: http.MethodPost, Path: Prefix + "/errors/seen",
		Summary: "Mark the errors seen", Tags: tags,
		Description: "Moves your seen time on the Errors page to now, so its changes count from here. For a person, or a token of one. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.ErrorChanges], error) {
		return reply(s.core.MarkErrorsSeen(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "get-error", Method: http.MethodGet, Path: Prefix + "/errors/{id}",
		Summary: "Show an error issue", Tags: tags,
		Description: "One error issue with its latest sample (a stack trace, a log excerpt or the 5xx counts, at most 8 KB, secret values masked), its hourly counts over 7 days, its service's releases that went live in them and, for a browser error, the site whose analytics say where it happened. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, in *ErrorPath) (*out[apitypes.ErrorIssueDetail], error) {
		return reply(s.core.GetError(ctx, actor, in.ID))
	})
	authed(s, a, huma.Operation{
		OperationID: "resolve-error", Method: http.MethodPost, Path: Prefix + "/errors/{id}/resolve",
		Summary: "Resolve an error issue", Tags: tags,
		Description: "Marks an issue resolved and resolves its alerts. If the error is seen again, the issue regresses and alerts. Issues also resolve by themselves after 7 days without an error. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *ErrorPath) (*out[apitypes.ErrorIssue], error) {
		return reply(s.core.ResolveError(ctx, actor, in.ID))
	})
	authed(s, a, huma.Operation{
		OperationID: "reopen-error", Method: http.MethodDelete, Path: Prefix + "/errors/{id}/resolve",
		Summary: "Reopen an error issue", Tags: tags,
		Description: "Opens a resolved or ignored issue again, undoing either. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *ErrorPath) (*out[apitypes.ErrorIssue], error) {
		return reply(s.core.ReopenError(ctx, actor, in.ID))
	})
	authed(s, a, huma.Operation{
		OperationID: "ignore-error", Method: http.MethodPost, Path: Prefix + "/errors/{id}/ignore",
		Summary: "Ignore an error issue", Tags: tags,
		Description: "Ignores an issue: it is resolved with its alerts, and seen again it keeps counting but stays ignored, without regressing or alerting. Lists of open issues leave it out. With until, more or spike it is ignored until then: seen after the time or the count, it comes back and alerts; spiking, it comes back with a spike alert. Without, for good. Ignoring an ignored issue changes how long. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ErrorPath
		Body *apitypes.IgnoreErrorRequest
	}) (*out[apitypes.ErrorIssue], error) {
		var req apitypes.IgnoreErrorRequest
		if in.Body != nil {
			req = *in.Body
		}
		return reply(s.core.IgnoreError(ctx, actor, in.ID, req))
	})
	authed(s, a, huma.Operation{
		OperationID: "unignore-error", Method: http.MethodDelete, Path: Prefix + "/errors/{id}/ignore",
		Summary: "Stop ignoring an error issue", Tags: tags,
		Description: "Stops ignoring an issue. It stays resolved: seen again, it regresses and alerts. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *ErrorPath) (*out[apitypes.ErrorIssue], error) {
		return reply(s.core.UnignoreError(ctx, actor, in.ID))
	})
}
