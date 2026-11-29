import {
  type QueryClient,
  queryOptions,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { ApiError, api, body, done, list } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/action";
import { useSeesPlatform } from "../../data/queries";

// Alerts and alert channels (ADR 0020). An org's alerts (its projects and
// services) are for its members and its channels; the platform's (servers,
// connections, Dock itself) for operators, on the console (ADR 0062).
// Open alerts stay live through `alert` events (applyAlertEvent); nothing
// polls.

type Schemas = components["schemas"];
export type Alert = Schemas["Alert"];
export type AlertChannel = Schemas["AlertChannel"];
export type NewAlertChannel = Schemas["CreateAlertChannelRequest"];
export type Severity = Alert["severity"];
/** The platform's outside heartbeat and how its last pings went (ADR 0097). */
export type Heartbeat = Schemas["Heartbeat"];
/** Which new vulnerabilities in live images alert (ADR 0074). */
export type VulnAlerts = Schemas["VulnAlertSettings"]["alert"];
/** The vulnerability setting, and whether the org has an alert channel. */
export type VulnAlertStatus = Schemas["VulnAlertStatus"];
/** Whose alerts: the current org's, or the platform's. */
export type AlertScope = "org" | "platform";

/** Alerts in the history the page loads; live events keep it at this. */
const HISTORY_LIMIT = 100;

/** The API's query for a scope: platform=true for the platform's. */
export const scopeQuery = (scope: AlertScope) =>
  scope === "platform" ? { platform: true } : {};

/** The CLI flag that picks the scope: --platform for the platform's. */
export const scopeFlag = (scope: AlertScope) =>
  scope === "platform" ? " --platform" : "";

export const alertKeys = {
  /** Open alerts, as the API orders them. */
  open: (scope: AlertScope) => ["alerts", scope, "open"] as const,
  /** Every alert, newest first. */
  all: (scope: AlertScope) => ["alerts", scope, "all"] as const,
  channels: (scope: AlertScope) => ["alerts", scope, "channels"] as const,
  vulns: ["alerts", "org", "vulnerabilities"] as const,
  heartbeat: ["alerts", "platform", "heartbeat"] as const,
};

export const alertQueries = {
  /** The outside heartbeat; null when none is set (the API's 404). */
  heartbeat: () =>
    queryOptions({
      queryKey: alertKeys.heartbeat,
      queryFn: async (): Promise<Heartbeat | null> => {
        try {
          return await body(api.GET("/api/v1/alerts/heartbeat"));
        } catch (err) {
          if (err instanceof ApiError && err.status === 404) return null;
          throw err;
        }
      },
    }),
  vulns: () =>
    queryOptions({
      queryKey: alertKeys.vulns,
      queryFn: () => body(api.GET("/api/v1/alerts/vulnerabilities")),
    }),
  open: (scope: AlertScope) =>
    queryOptions({
      queryKey: alertKeys.open(scope),
      queryFn: () =>
        list(
          api.GET("/api/v1/alerts", {
            params: { query: scopeQuery(scope) },
          }),
        ),
    }),
  all: (scope: AlertScope) =>
    queryOptions({
      queryKey: alertKeys.all(scope),
      queryFn: () =>
        list(
          api.GET("/api/v1/alerts", {
            params: {
              query: { ...scopeQuery(scope), all: true, limit: HISTORY_LIMIT },
            },
          }),
        ),
    }),
  channels: (scope: AlertScope) =>
    queryOptions({
      queryKey: alertKeys.channels(scope),
      queryFn: () =>
        list(
          api.GET("/api/v1/alerts/channels", {
            params: { query: scopeQuery(scope) },
          }),
        ),
    }),
};

export const useOpenAlerts = (scope: AlertScope) =>
  useSuspenseQuery(alertQueries.open(scope)).data;
export const useAllAlerts = (scope: AlertScope) =>
  useSuspenseQuery(alertQueries.all(scope)).data;
export const useAlertChannels = (scope: AlertScope) =>
  useSuspenseQuery(alertQueries.channels(scope)).data;

/**
 * The org's open alerts, for its members (the sidebar, a project's
 * problems); empty while loading or when the caller is in no org.
 */
export function useOrgOpenAlerts(): Alert[] {
  return useQuery(alertQueries.open("org")).data ?? [];
}

/** The platform's open alerts for operators (the console); else empty. */
export function usePlatformOpenAlerts(): Alert[] {
  const operator = useSeesPlatform();
  return (
    useQuery({ ...alertQueries.open("platform"), enabled: operator }).data ?? []
  );
}

/** The platform alert three failed heartbeat pings in a row open. */
export const isHeartbeatAlert = (a: Alert) =>
  a.kind === "connection_failed" && a.target?.connection === "heartbeat";

const rank = (s: Severity) => (s === "critical" ? 0 : 1);

/** Critical first, then newest first, as the API orders open alerts. */
export const byUrgency = (a: Alert, b: Alert) =>
  rank(a.severity) - rank(b.severity) || b.id - a.id;

/**
 * An alert opened, changed or resolved: patch its scope's open list and
 * full history, where cached.
 */
export function applyAlertEvent(queryClient: QueryClient, alert: Alert) {
  const scope: AlertScope = alert.platform ? "platform" : "org";
  queryClient.setQueryData<Alert[]>(alertKeys.open(scope), (list) => {
    if (!list) return list;
    const rest = list.filter((a) => a.id !== alert.id);
    return alert.resolved_at ? rest : [...rest, alert].sort(byUrgency);
  });
  // The heartbeat's own alert opens and resolves with its pings: the
  // console's status line (if open) reads how they went again.
  if (isHeartbeatAlert(alert))
    queryClient.invalidateQueries({ queryKey: alertKeys.heartbeat });
  queryClient.setQueryData<Alert[]>(alertKeys.all(scope), (list) =>
    list
      ? [alert, ...list.filter((a) => a.id !== alert.id)]
          .sort((a, b) => b.id - a.id)
          .slice(0, HISTORY_LIMIT)
      : list,
  );
}

const useAlertAction = <Vars, Data>(
  mutationFn: (vars: Vars) => Promise<Data>,
) => useAction(mutationFn, () => [["alerts"], ["audit"]]);

export const useVulnAlerts = () =>
  useSuspenseQuery(alertQueries.vulns()).data.alert;

export const useSetVulnAlerts = () =>
  useAlertAction((alert: VulnAlerts) =>
    body(api.PUT("/api/v1/alerts/vulnerabilities", { body: { alert } })),
  );

export const useResolveAlert = () =>
  useAlertAction((id: number) =>
    body(api.POST("/api/v1/alerts/{id}/resolve", { params: { path: { id } } })),
  );

/**
 * Adds a channel. It changes the scope's channel list and, for an org,
 * whether it has one, which is patched here rather than refetched: the
 * setup hint (SetupHint.tsx) goes as soon as the answer is in. A read of
 * it still in flight is cancelled first, so its older answer can't bring
 * the hint back.
 */
export function useCreateAlertChannel(scope: AlertScope) {
  const queryClient = useQueryClient();
  return useAction(
    async (input: NewAlertChannel) => {
      const created = await body(
        api.POST("/api/v1/alerts/channels", {
          params: { query: scopeQuery(scope) },
          body: input,
        }),
      );
      if (scope === "org") {
        // A read that started before the channel existed would put false
        // back: drop it, then patch, or read again when nothing is cached.
        await queryClient.cancelQueries({ queryKey: alertKeys.vulns });
        if (queryClient.getQueryData(alertKeys.vulns))
          queryClient.setQueryData<VulnAlertStatus>(alertKeys.vulns, (s) =>
            s ? { ...s, has_channels: true } : s,
          );
        else queryClient.invalidateQueries({ queryKey: alertKeys.vulns });
      }
      return created;
    },
    () => [alertKeys.channels(scope), ["audit"]],
  );
}

export const useRemoveAlertChannel = (scope: AlertScope) =>
  useAlertAction((channel: string) =>
    done(
      api.DELETE("/api/v1/alerts/channels/{channel}", {
        params: { path: { channel }, query: scopeQuery(scope) },
      }),
    ),
  );

export const useTestAlertChannel = (scope: AlertScope) =>
  useAlertAction((channel: string) =>
    body(
      api.POST("/api/v1/alerts/channels/{channel}/test", {
        params: { path: { channel }, query: scopeQuery(scope) },
      }),
    ),
  );

export const useHeartbeat = () =>
  useSuspenseQuery(alertQueries.heartbeat()).data;

const useHeartbeatAction = <Vars, Data>(
  mutationFn: (vars: Vars) => Promise<Data>,
) => useAction(mutationFn, () => [alertKeys.heartbeat, ["audit"]]);

/**
 * Sets or replaces the heartbeat, pinging every `minutes`. The URL is a
 * secret: `url` is read when the call is made, so it is never among the
 * call's variables, which the mutation cache keeps.
 */
export const useSetHeartbeat = (url: () => string) =>
  useHeartbeatAction((minutes: number) =>
    body(
      api.PUT("/api/v1/alerts/heartbeat", { body: { url: url(), minutes } }),
    ),
  );

export const useRemoveHeartbeat = () =>
  useHeartbeatAction(() => done(api.DELETE("/api/v1/alerts/heartbeat")));

/** Sends a ping now and says how it went. */
export const useTestHeartbeat = () =>
  useHeartbeatAction(() => body(api.POST("/api/v1/alerts/heartbeat/test")));
