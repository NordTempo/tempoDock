package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

const (
	servicesPath = envPathT + "/services"
	servicePathT = servicesPath + "/{service}"
)

func registerServices(s *Server, a huma.API) {
	tags := []string{"services"}
	authed(s, a, huma.Operation{
		OperationID: "list-services", Method: http.MethodGet, Path: servicesPath,
		Summary: "List services", Description: "Includes archived services.", Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *EnvPath) (*out[[]apitypes.Service], error) {
		return reply(s.core.ListServices(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "create-service", Method: http.MethodPost, Path: servicesPath,
		Summary: "Create a service", Description: "Creates the service without deploying it. Scope: deploy.",
		Tags: tags, DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		EnvPath
		Body apitypes.CreateServiceRequest
	}) (*out[apitypes.Service], error) {
		return reply(s.core.CreateService(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "get-service", Method: http.MethodGet, Path: servicePathT,
		Summary: "Get a service", Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.Service], error) {
		return reply(s.core.GetService(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "update-service", Method: http.MethodPatch, Path: servicePathT,
		Summary: "Stage settings changes", Description: "Changed settings are staged; they go live on the next deploy of the service or when the environment's changes are applied (`apply: true` does that now). Scope: deploy.",
		Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.UpdateServiceRequest
	}) (*out[apitypes.ChangeResult], error) {
		return reply(s.core.UpdateService(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "rename-service", Method: http.MethodPost, Path: servicePathT + "/rename",
		Summary: "Rename a service", Description: "Changes its name, and with it its address on the environment's network; its ID, volumes, domains, settings and history stay. " +
			"A running service is deployed first with both names, so nothing is renamed if that fails, and the call waits for it; one with a volume stops for as long as a deploy of it takes. " +
			"Then every `${{service.KEY}}` reference to it follows, and the running services whose variables change are deployed again. " +
			"`by_hand` lists variables with the old address typed in, which stay: the service answers to its old name while a running service uses it. " +
			"`dry_run` only reports what would happen; with the current name, for any new one. Refused for a preview's services, and while the service is deploying, being restored or moving. Scope: admin.",
		Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.RenameServiceRequest
	}) (*out[apitypes.RenameServiceResult], error) {
		return reply(s.core.RenameService(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "archive-service", Method: http.MethodPost, Path: servicePathT + "/archive",
		Summary: "Archive a service", Description: "Removes its routes, then stops its container in the background. Volumes and history are kept. Scope: admin.",
		Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.Service], error) {
		return reply(s.core.ArchiveService(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "stop-service", Method: http.MethodPost, Path: servicePathT + "/stop",
		Summary: "Stop a service", Description: "Its domains answer 503, then its container is removed. The active release, volumes, domains and variables are kept. Stopping a stopped service changes nothing. Refused while a deploy is in progress. Start it again with `/start` or any deploy. Scope: deploy.",
		Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.Service], error) {
		return reply(s.core.StopService(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "start-service", Method: http.MethodPost, Path: servicePathT + "/start",
		Summary: "Start a stopped service", Description: "Creates a new release identical to the active one (source restart), through the same health-checked path. The service runs again once it is live; if it fails, the service stays stopped. 409 if the service isn't stopped. Scope: deploy.",
		Tags: tags, DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.Release], error) {
		return reply(s.core.StartService(ctx, actor, in.ref()))
	})

	tags = []string{"volumes"}
	authed(s, a, huma.Operation{
		OperationID: "list-volumes", Method: http.MethodGet, Path: servicePathT + "/volumes",
		Summary: "List volumes", Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[[]apitypes.Volume], error) {
		return reply(s.core.ListVolumes(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "add-volume", Method: http.MethodPost, Path: servicePathT + "/volumes",
		Summary: "Stage a volume", Description: "A service with a volume is stateful: deploys stop the old container before starting the new one. Volumes are never deleted as a side effect. Scope: deploy.",
		Tags: tags, DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.AddVolumeRequest
	}) (*out[apitypes.ChangeResult], error) {
		return reply(s.core.AddVolume(ctx, actor, in.ref(), in.Body))
	})
}

func registerDomains(s *Server, a huma.API) {
	tags := []string{"domains"}
	authed(s, a, huma.Operation{
		OperationID: "list-domains", Method: http.MethodGet, Path: servicePathT + "/domains",
		Summary: "List domains", Description: "With status and the exact DNS records to create.", Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[[]apitypes.Domain], error) {
		return reply(s.core.ListDomains(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "add-domain", Method: http.MethodPost, Path: servicePathT + "/domains",
		Summary: "Add a domain", Description: "Any hostname, unique across all services. A custom hostname routes once its TXT record (verification) proves the org controls it, unless it needs none: generated, under the server's base domain, from Cloudflare, or added by an operator. Another org's verified hostname is refused (hostname_taken). DNS can be set up before or after. With cloudflare, a hostname in a zone connected to Dock, which Dock routes through the server's Cloudflare tunnel (creating or adopting it) with a proxied CNAME: on a direct server it is served to the tunnel only, next to the public IP; a record Dock didn't make at that name is refused (hostname_taken). Scope: deploy.",
		Tags: tags, DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.AddDomainRequest
	}) (*out[apitypes.DomainChange], error) {
		return reply(s.core.AddDomain(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "list-paths", Method: http.MethodGet, Path: servicePathT + "/paths",
		Summary: "List paths", Description: "The paths of other services' domains that go to this service. A domain's own paths are in its `paths`.", Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[[]apitypes.DomainPath], error) {
		return reply(s.core.ListPaths(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "set-path", Method: http.MethodPut, Path: servicePathT + "/paths",
		Summary: "Send a path of a domain to a service", Description: "example.com/api, with everything under it, goes to this service; the domain's own service keeps the rest. The longest path that fits a request wins. A path is protected as its service is, or as the domain's when that has no protection, and answers 503 while its service isn't running. The domain is in the same environment, or in another project whose environment is on the same server. Scope: deploy, in the domain's environment too.",
		Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.SetPathRequest
	}) (*out[apitypes.PathChange], error) {
		return reply(s.core.SetPath(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "remove-path", Method: http.MethodDelete, Path: servicePathT + "/paths",
		Summary: "Remove a path", Description: "Its requests go where a shorter path of the domain sends them, or to the domain's own service. The service named is the one the path goes to, or the domain's own. Scope: deploy.", Tags: tags, DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Hostname string `query:"hostname" required:"true"`
		Path     string `query:"path" required:"true" example:"/api"`
	}) (*struct{}, error) {
		return nil, s.core.RemovePath(ctx, actor, in.ref(), in.Hostname, in.Path)
	})
	authed(s, a, huma.Operation{
		OperationID: "generate-domain", Method: http.MethodPost, Path: servicePathT + "/domains/generate",
		Summary: "Generate a domain", Description: "A hostname under the server's base domain; no DNS work needed. Scope: deploy.",
		Tags: tags, DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.DomainChange], error) {
		return reply(s.core.GenerateDomain(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "remove-domain", Method: http.MethodDelete, Path: servicePathT + "/domains/{hostname}",
		Summary: "Remove a domain", Description: "Scope: deploy.", Tags: tags, DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Hostname string `path:"hostname"`
	}) (*struct{}, error) {
		return nil, s.core.RemoveDomain(ctx, actor, in.ref(), in.Hostname)
	})
	authed(s, a, huma.Operation{
		OperationID: "check-domain", Method: http.MethodPost, Path: servicePathT + "/domains/{hostname}/check",
		Summary: "Check a domain now", Description: "Checks its TXT record (while it isn't verified), DNS and certificate now instead of at the next retry, and returns it. Scope: deploy.", Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Hostname string `path:"hostname"`
	}) (*out[apitypes.Domain], error) {
		return reply(s.core.CheckDomainNow(ctx, actor, in.ref(), in.Hostname))
	})

	tags = []string{"access"}
	authed(s, a, huma.Operation{
		OperationID: "get-access", Method: http.MethodGet, Path: servicePathT + "/access",
		Summary: "Who can open the service", Description: "Covers all of the service's domains.", Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.Access], error) {
		return reply(s.core.ServiceAccess(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "set-access", Method: http.MethodPut, Path: servicePathT + "/access",
		Summary: "Change who can open the service",
		Description: "public: anyone. password: HTTP basic auth with a username and password. " +
			"login: members signed in to Dock who can read the service. Takes effect at once on every domain of the service. Scope: deploy.",
		Tags: tags,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.SetAccessRequest
	}) (*out[apitypes.Access], error) {
		return reply(s.core.SetServiceAccess(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "grant-access", Method: http.MethodPost, Path: Prefix + "/access/grants",
		Summary:     "Open a login-protected domain",
		Description: "Returns the domain's sign-in URL with a one-minute grant for the caller. Dock's /access page sends the browser there. Scope: read on the service's environment.",
		Tags:        tags,
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.AccessGrantRequest
	}) (*out[apitypes.AccessGrant], error) {
		return reply(s.core.GrantAccess(ctx, actor, in.Body))
	})
}
