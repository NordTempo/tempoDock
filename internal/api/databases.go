package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

func registerDatabases(s *Server, a huma.API) {
	authed(s, a, huma.Operation{
		OperationID: "list-databases", Method: http.MethodGet, Path: Prefix + "/org/databases",
		Summary: "List databases", Tags: []string{"databases"},
		Description: "Every database of the organization that you can see, by project, environment and name: its state, memory, the services that use it and its latest backup. Previews' databases are left out. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[[]apitypes.OrgDatabase], error) {
		return reply(s.core.ListDatabases(ctx, actor))
	})
}
