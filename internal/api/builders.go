package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

const builderPathT = Prefix + "/builders/{server}"

// registerBuilders adds the builders' endpoints (ADR 0113): the servers
// that build, their settings in Dock, and BuildKit's state on each.
func registerBuilders(s *Server, a huma.API) {
	tags := []string{"builders"}
	authed(s, a, huma.Operation{
		OperationID: "list-builders", Method: http.MethodGet, Path: Prefix + "/builders",
		Summary: "List builders", Tags: tags,
		Description: "The servers that build images, with BuildKit's state on each, its caps, parallel builds, build timeout, what it builds and scans, and whether images can move between servers (the registry). Operators only.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.Builders], error) {
		return reply(s.core.ListBuilders(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "add-builder", Method: http.MethodPost, Path: Prefix + "/builders",
		Summary: "Add a builder", Tags: tags, DefaultStatus: http.StatusCreated,
		Description: "Makes a server a builder: Dock turns building on there. Unset, it builds every kind for every org, one at a time, with memory sized from the server. Operators only.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.AddBuilderRequest
	}) (*out[apitypes.Builder], error) {
		return reply(s.core.AddBuilder(ctx, actor, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "update-builder", Method: http.MethodPatch, Path: builderPathT,
		Summary: "Update a builder", Tags: tags,
		Description: "Changes a builder's memory and CPU caps, parallel builds, build timeout, the kinds it builds, its limit to orgs or projects, and what it scans. New caps take effect when no build runs there. Operators only.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServerPath
		Body apitypes.UpdateBuilderRequest
	}) (*out[apitypes.Builder], error) {
		return reply(s.core.UpdateBuilder(ctx, actor, in.Server, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "remove-builder", Method: http.MethodDelete, Path: builderPathT,
		Summary: "Remove a builder", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "Stops a server building: builds running there finish, new ones go to other builders. Its settings stay for if it builds again. Operators only.",
	}, func(ctx context.Context, actor core.Actor, in *ServerPath) (*struct{}, error) {
		return nil, s.core.RemoveBuilder(ctx, actor, in.Server)
	})
}
