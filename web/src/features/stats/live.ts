import { useQueryClient } from "@tanstack/react-query";
import { useState, useSyncExternalStore } from "react";
import { useEventStream } from "../../api/events";
import { patchService } from "../../data/live";
import { keys } from "../../data/queries";
import type {
  ServerDetail,
  ServerUsage,
  ServiceRef,
  ServiceUsage,
} from "../../data/types";

const onVisibility = (notify: () => void) => {
  document.addEventListener("visibilitychange", notify);
  return () => document.removeEventListener("visibilitychange", notify);
};

/** True while the browser tab is visible. */
export const usePageVisible = () =>
  useSyncExternalStore(
    onVisibility,
    () => document.visibilityState === "visible",
  );

/** "live", "paused" (tab hidden) or "lost" (the stream failed). */
export type LiveState = "live" | "paused" | "lost";

/**
 * Follows an SSE stream of `event` (default "sample") while the tab is
 * visible and `url` is set, and says whether it is live, paused or lost.
 */
export function useLiveStream<T>(
  url: string | null,
  onSample: (sample: T) => void,
  event = "sample",
) {
  const visible = usePageVisible();
  const [lost, setLost] = useState<string | null>(null);
  useEventStream<T>(
    url && visible && !lost ? url : null,
    [event],
    (_, sample) => onSample(sample),
    { onClose: (error) => setLost(error ?? "stream ended") },
  );
  const state: LiveState = lost ? "lost" : visible ? "live" : "paused";
  return state;
}

/** Keeps a server's latest sample (`server.usage` of its detail) live. */
export function useLiveServer(name: string) {
  const queryClient = useQueryClient();
  return useLiveStream<ServerUsage>(
    `/api/v1/servers/${encodeURIComponent(name)}/stats/live`,
    (usage) =>
      queryClient.setQueryData<ServerDetail>(
        keys.server(name),
        (d) => d && { ...d, server: { ...d.server, usage } },
      ),
  );
}

/** Keeps a service's `usage` in its project overview live. */
export function useLiveService(ref: ServiceRef) {
  const queryClient = useQueryClient();
  const path = [ref.project, ref.environment, ref.service].map(
    encodeURIComponent,
  );
  return useLiveStream<ServiceUsage>(
    `/api/v1/projects/${path[0]}/environments/${path[1]}/services/${path[2]}/stats/live`,
    (usage) =>
      patchService(queryClient, ref, (s) => ({
        ...s,
        service: { ...s.service, usage },
      })),
  );
}
