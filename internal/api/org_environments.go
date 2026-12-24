package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

// OrgEnvironmentPath names one of the organization's environments.
type OrgEnvironmentPath struct {
	Name string `path:"name" maxLength:"32"`
}

// registerOrgEnvironments registers the environments an organization
// defines and the servers they can run on.
func registerOrgEnvironments(s *Server, a huma.API) {
	tags := []string{"organizations"}
	const envs = Prefix + "/org/environments"
	authed(s, a, huma.Operation{
		OperationID: "list-org-environments", Method: http.MethodGet, Path: envs,
		Summary: "The organization's environments", Tags: tags,
		Description: "The environments its projects can have; `previews` stands for the previews of pull requests. " +
			"The servers it runs on are only for the organization's admins and platform operators. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[[]apitypes.OrgEnvironment], error) {
		return reply(s.core.ListOrgEnvironments(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "set-org-environment", Method: http.MethodPut, Path: envs + "/{name}",
		Summary: "Set where an environment runs", Tags: tags,
		Description: "Defines the environment, or changes which servers it runs on: `servers`, or `any_server`. " +
			"New ones are created there, and moves and drains take existing ones only there; until then those stay where they are. Scope: admin, unlimited.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		OrgEnvironmentPath
		Body apitypes.SetOrgEnvironmentRequest
	}) (*out[apitypes.OrgEnvironment], error) {
		return reply(s.core.SetOrgEnvironment(ctx, actor, in.Name, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "remove-org-environment", Method: http.MethodDelete, Path: envs + "/{name}",
		Summary: "Remove an environment from the organization", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "Projects that have it keep it. `production` and `previews` can't be removed. Scope: admin, unlimited.",
	}, func(ctx context.Context, actor core.Actor, in *OrgEnvironmentPath) (*struct{}, error) {
		return nil, s.core.RemoveOrgEnvironment(ctx, actor, in.Name)
	})
	authed(s, a, huma.Operation{
		OperationID: "list-org-servers", Method: http.MethodGet, Path: Prefix + "/org/servers",
		Summary: "The servers the organization may use", Tags: tags,
		Description: "What its environments can run on. Scope: admin, unlimited; or a platform operator.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[[]apitypes.OrgServer], error) {
		return reply(s.core.ListOrgServers(ctx, actor))
	})
}
