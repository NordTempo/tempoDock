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
	authed(s, a, huma.Operation{
		OperationID: "create-database", Method: http.MethodPost, Path: Prefix + "/org/databases",
		Summary: "Create a shared database", Tags: []string{"databases"}, DefaultStatus: http.StatusCreated,
		Description: "Makes a database that several projects can use, and deploys it. It is a service of the same name in a project of kind database, so everything that takes a service (logs, backups, settings) works on it. Scope: admin.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.CreateDatabaseRequest
	}) (*out[apitypes.Service], error) {
		return reply(s.core.CreateSharedDatabase(ctx, actor, in.Body))
	})
	one := Prefix + "/org/databases/{database}"
	authed(s, a, huma.Operation{
		OperationID: "get-shared-database", Method: http.MethodGet, Path: one,
		Summary: "Read a shared database", Tags: []string{"databases"},
		Description: "The projects connected to a shared database, what each may do and how many connections it has. Connections of projects you can't see are counted only. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		SharedDatabasePath
		Environment string `query:"environment" doc:"The database's environment. Default: production, or its only one"`
	}) (*out[apitypes.SharedDatabase], error) {
		return reply(s.core.SharedDatabase(ctx, actor, in.Database, in.Environment))
	})
	authed(s, a, huma.Operation{
		OperationID: "connect-database", Method: http.MethodPost, Path: one + "/connections",
		Summary: "Connect a project to a shared database", Tags: []string{"databases"}, DefaultStatus: http.StatusCreated,
		Description: "Gives a project's environment a login of its own, to a new database or to one another project has there (data), and sets a service's variable to its address, which deploys the service. With `from`, the project's own Postgres moves into a shared one instead. Both must be on the same server. Scope: admin.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		SharedDatabasePath
		Body apitypes.ConnectDatabaseRequest
	}) (*out[apitypes.DatabaseConnection], error) {
		return reply(s.core.ConnectDatabase(ctx, actor, in.Database, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "disconnect-database", Method: http.MethodDelete, Path: one + "/connections/{project}/{environment}",
		Summary: "Remove a project's access to a shared database", Tags: []string{"databases"},
		Description: "Its password stops working at once and the variables that used it are unset, which deploys their services. The data stays. With `into`, a Postgres service of the project, the data moves there first, in place of what that held (a snapshot keeps it), and the services use that one instead. Scope: admin.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		SharedDatabasePath
		Project     string `path:"project"`
		Environment string `path:"environment"`
		Data        string `query:"data" doc:"Which database's connection, when the project has several here"`
		Into        string `query:"into" doc:"The project's own Postgres service to move its data to first"`
	}) (*out[apitypes.DatabaseDisconnected], error) {
		return reply(s.core.DisconnectDatabase(ctx, actor, in.Database, core.EnvRef{Project: in.Project, Environment: in.Environment}, in.Data, in.Into))
	})
	authed(s, a, huma.Operation{
		OperationID: "renew-database-password", Method: http.MethodPost, Path: one + "/connections/{project}/{environment}/password",
		Summary: "Give a project a new password for a shared database", Tags: []string{"databases"},
		Description: "Makes a new login beside the old one and deploys the services that use it. The old one ends once nothing runs with it. Asked again before that, it makes no other one and deploys those that are left. Scope: admin.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		SharedDatabasePath
		Project     string `path:"project"`
		Environment string `path:"environment"`
		Data        string `query:"data" doc:"Which database's connection, when the project has several here"`
	}) (*out[apitypes.NewDatabasePassword], error) {
		return reply(s.core.NewDatabasePassword(ctx, actor, in.Database, core.EnvRef{Project: in.Project, Environment: in.Environment}, in.Data))
	})
	authed(s, a, huma.Operation{
		OperationID: "end-database-password", Method: http.MethodDelete, Path: one + "/connections/{project}/{environment}/password",
		Summary: "End a project's old password for a shared database", Tags: []string{"databases"}, DefaultStatus: http.StatusNoContent,
		Description: "Ends the password from before the latest new one now. What still runs with it loses the database until it deploys. Refused when no old one works any more. Scope: admin.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		SharedDatabasePath
		Project     string `path:"project"`
		Environment string `path:"environment"`
		Data        string `query:"data" doc:"Which database's connection, when the project has several here"`
	}) (*struct{}, error) {
		return nil, s.core.EndDatabasePassword(ctx, actor, in.Database, core.EnvRef{Project: in.Project, Environment: in.Environment}, in.Data)
	})
	authed(s, a, huma.Operation{
		OperationID: "delete-shared-data", Method: http.MethodDelete, Path: one + "/data/{data}",
		Summary: "Delete data of a shared database", Tags: []string{"databases"}, DefaultStatus: http.StatusNoContent,
		Description: "Deletes a database inside a shared one, with all in it. Refused while a project is connected to it. Backups keep it for as long as they are kept. Scope: admin.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		SharedDatabasePath
		Data        string `path:"data" doc:"The database inside it, one of its unused ones"`
		Environment string `query:"environment" doc:"The shared database's environment. Default: production, or its only one"`
	}) (*struct{}, error) {
		return nil, s.core.DeleteSharedData(ctx, actor, in.Database, in.Environment, in.Data)
	})
}

// SharedDatabasePath names a shared database.
type SharedDatabasePath struct {
	Database string `path:"database" doc:"The shared database's name"`
}
