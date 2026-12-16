import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { api, body, done } from "../../api/client";
import { useEventStream } from "../../api/events";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";

export type ServerContainers = components["schemas"]["ServerContainers"];
export type ServerContainer = components["schemas"]["ServerContainer"];

export const containersKey = (server: string) =>
  ["servers", server, "containers"] as const;

/** Every container on a server, Dock's or not, read once with the page. */
export const containersQuery = (server: string) =>
  queryOptions({
    queryKey: containersKey(server),
    queryFn: async (): Promise<ServerContainers> => {
      const l = await body(
        api.GET("/api/v1/servers/{server}/containers", {
          params: { path: { server } },
        }),
      );
      return { ...l, containers: l.containers ?? [] };
    },
    staleTime: 10_000,
  });

/**
 * Keeps containersQuery current while `on`: the daemon sends the list
 * every 10 seconds over one stream, which closes when `on` turns false.
 */
export function useLiveContainers(server: string, on: boolean) {
  const queryClient = useQueryClient();
  useEventStream<ServerContainers>(
    on ? `/api/v1/servers/${encodeURIComponent(server)}/containers/live` : null,
    ["containers"],
    (_, l) =>
      queryClient.setQueryData(containersKey(server), {
        ...l,
        containers: l.containers ?? [],
      }),
  );
}

export type ContainerAction = "start" | "stop" | "restart" | "remove";

/**
 * Starts, stops, restarts or removes a container Dock doesn't manage; the
 * list is read again afterwards.
 */
export const useContainerAction = (server: string) =>
  useAction(
    ({ id, action }: { id: string; action: ContainerAction }) => {
      const path = { params: { path: { server, container: id } } };
      if (action === "remove")
        return done(
          api.DELETE("/api/v1/servers/{server}/containers/{container}", path),
        );
      return done(
        api.POST(
          `/api/v1/servers/{server}/containers/{container}/${action}`,
          path,
        ),
      );
    },
    () => [containersKey(server), ["audit"]],
  );
