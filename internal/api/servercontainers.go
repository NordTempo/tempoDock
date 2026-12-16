package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/node"
)

// ServerContainerPath addresses one container on a server.
type ServerContainerPath struct {
	ServerPath
	Container string `path:"container" doc:"Container name, ID, or an ID prefix of 12 or more"`
}

const containerRules = "Only containers Dock doesn't manage, on a server whose root shell is on, by a person holding servers.shell (an operator in the console or with a platform login, never a token)."

func registerServerContainers(s *Server, a huma.API, tags []string) {
	authed(s, a, huma.Operation{
		OperationID: "list-server-containers", Method: http.MethodGet, Path: serverPathT + "/containers",
		Summary: "Every container on a server", Tags: tags,
		Description: "Every container Docker has on the server, running or not: services', Dock's own (BuildKit, the registry, jobs), another Dock install's and every other, with Docker's state, published ports and the running ones' CPU and memory. Services' first, then Dock's, then the rest. `actions` says whether the caller may act on the ones Dock doesn't manage. One Docker list call and a cgroup read: cheap enough to poll. 503 while the server is offline. Operators only.",
		Errors:      withOffline,
	}, func(ctx context.Context, actor core.Actor, in *ServerPath) (*out[apitypes.ServerContainers], error) {
		return reply(s.core.ServerContainers(ctx, actor, in.Server))
	})
	sse(s, a, huma.Operation{
		OperationID: "server-containers-live", Method: http.MethodGet, Path: serverPathT + "/containers/live",
		Summary: "Every container on a server, live", Tags: tags, Errors: withOffline,
		Description: "A `containers` event with the list (as list-server-containers answers) now and every 10 seconds while connected; a failed read ends the stream. Operators only.",
	}, []string{"containers"}, sseFormat[apitypes.ServerContainers]{
		name: func(apitypes.ServerContainers) string { return "containers" },
	}, func(ctx context.Context, actor core.Actor, in *ServerPath) (core.Stream[apitypes.ServerContainers], error) {
		return s.core.ServerContainersLive(ctx, actor, in.Server)
	})
	for _, act := range []node.ContainerAction{node.ContainerStart, node.ContainerStop, node.ContainerRestart} {
		authed(s, a, huma.Operation{
			OperationID: string(act) + "-server-container", Method: http.MethodPost, Path: serverPathT + "/containers/{container}/" + string(act),
			Summary: fmt.Sprintf("%s a container Dock doesn't manage", cases[act]), Tags: tags, DefaultStatus: http.StatusNoContent,
			Description: "Stop and restart wait 10 seconds for it to exit before killing it. Audited as server.container." + string(act) + ". A browser session confirms it's you when its sign-in is older than 15 minutes. " + containerRules,
			Errors:      withOffline,
		}, func(ctx context.Context, actor core.Actor, in *ServerContainerPath) (*struct{}, error) {
			return nil, s.core.ControlServerContainer(ctx, actor, in.Server, in.Container, act)
		})
	}
	authed(s, a, huma.Operation{
		OperationID: "remove-server-container", Method: http.MethodDelete, Path: serverPathT + "/containers/{container}",
		Summary: "Remove a container Dock doesn't manage", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "A stopped container only (409 for a running one), never forced, and its volumes stay. Audited as server.container.remove. A browser session confirms it's you when its sign-in is older than 15 minutes. " + containerRules,
		Errors:      withOffline,
	}, func(ctx context.Context, actor core.Actor, in *ServerContainerPath) (*struct{}, error) {
		return nil, s.core.ControlServerContainer(ctx, actor, in.Server, in.Container, node.ContainerRemove)
	})
	sse(s, a, huma.Operation{
		OperationID: "server-container-logs", Method: http.MethodGet, Path: serverPathT + "/containers/{container}/logs",
		Summary: "Logs of a container Dock doesn't manage", Tags: tags,
		Description: "Its output as Docker keeps it. Opening it is audited as server.container.logs. " + containerRules,
	}, []string{"line"}, sseFormat[apitypes.LogLine]{
		name: func(apitypes.LogLine) string { return "line" },
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServerContainerPath
		Follow bool   `query:"follow" doc:"Keep streaming new lines"`
		Tail   int    `query:"tail" default:"100" minimum:"0" doc:"Last N lines of backlog; 0 for all"`
		Since  string `query:"since" doc:"RFC 3339 time or a duration like 10m"`
	}) (core.Stream[apitypes.LogLine], error) {
		q := core.LogQuery{Follow: in.Follow, Tail: in.Tail}
		since, err := parseSince(in.Since)
		if err != nil {
			return nil, err
		}
		q.Since = since
		return s.core.ServerContainerLogs(ctx, actor, in.Server, in.Container, q)
	})
}

var cases = map[node.ContainerAction]string{node.ContainerStart: "Start", node.ContainerStop: "Stop", node.ContainerRestart: "Restart"}
