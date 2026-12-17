import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { api, body, done } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";
import { useLiveStream } from "../stats/live";

export type ServerContainers = components["schemas"]["ServerContainers"];
export type ServerContainer = components["schemas"]["ServerContainer"];

/** Outside ["servers"], so the audit events that refetch servers don't
 * read every container again. */
export const containersKey = (server: string) =>
  ["server-containers", server] as const;

/** Where the server page lists a container: a service's sidecar is Dock's. */
export type Group = "services" | "dock" | "other";

/** Which group a container is listed in. */
export function groupOf(c: ServerContainer): Group {
  if (c.owner === "service") return c.role ? "dock" : "services";
  return c.owner === "dock" ? "dock" : "other";
}

/** The states Docker removes a container in without force, as the
 * daemon allows. */
export const removable = ["created", "exited", "dead"];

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
 * Keeps containersQuery current while `on` and the tab is visible: the
 * daemon sends the list every 10 seconds over one stream. Says whether
 * it is live, paused or lost; a lost one stays lost until remounted.
 */
export function useLiveContainers(server: string, on: boolean) {
  const queryClient = useQueryClient();
  return useLiveStream<ServerContainers>(
    on ? `/api/v1/servers/${encodeURIComponent(server)}/containers/live` : null,
    (l) =>
      queryClient.setQueryData(containersKey(server), {
        ...l,
        containers: l.containers ?? [],
      }),
    "containers",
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
