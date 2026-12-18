import {
  type QueryClient,
  queryOptions,
  useQuery,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { ApiError, api, body, done, list } from "../../api/client";
import type { components, operations } from "../../api/schema";
import { useAction } from "../../data/action";
import { useSeesPlatform } from "../../data/queries";

// Alerts and alert channels (ADR 0020). An org's alerts (its projects and
// connections, Dock itself) for operators, on the console (ADR 0062).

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

const HISTORY_LIMIT = 100;

const errorKinds = new Set<string>([
  "new_error",
  "error_regressed",
  "error_spike",
]);

/**
 * A new, returning or spiking error: the Errors page lists those, so no
 * alert list, count or project shows them (ADR 2026-12-17).
 */
export const isErrorAlert = (a: Alert) => errorKinds.has(a.kind);

/**
 * GET /api/v1/alerts with the given query, less its error alerts
 * (isErrorAlert): every alert list in the UI reads through it.
 */
export const fetchAlerts = async (
  query: NonNullable<operations["list-alerts"]["parameters"]["query"]>,
) =>
  (await list(api.GET("/api/v1/alerts", { params: { query } }))).filter(
    (a) => !isErrorAlert(a),
  );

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
      queryFn: () => fetchAlerts(scopeQuery(scope)),
    }),
  all: (scope: AlertScope) =>
    queryOptions({
      queryKey: alertKeys.all(scope),
      queryFn: () =>
        fetchAlerts({ ...scopeQuery(scope), all: true, limit: HISTORY_LIMIT }),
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
 * full history, where cached. Error alerts stay out (isErrorAlert).
 */
export function applyAlertEvent(queryClient: QueryClient, alert: Alert) {
  if (isErrorAlert(alert)) return;
  const scope: AlertScope = alert.platform ? "platform" : "org";
  queryClient.setQueryData<Alert[]>(alertKeys.open(scope), (list) => {
    if (!list) return list;
    const rest = list.filter((a) => a.id !== alert.id);
    return alert.resolved_at ? rest : [...rest, alert].sort(byUrgency);
  });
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
 * whether it has one (the setup hint, SetupHint.tsx), not the alerts:
 * those two are read again once the call ends, failed or not, so the
 * hint follows what the server holds for the org shown by then.
 */
export const useCreateAlertChannel = (scope: AlertScope) =>
  useAction(
    (input: NewAlertChannel) =>
      body(
        api.POST("/api/v1/alerts/channels", {
          params: { query: scopeQuery(scope) },
          body: input,
        }),
      ),
    () =>
      scope === "org"
        ? [alertKeys.channels(scope), alertKeys.vulns, ["audit"]]
        : [alertKeys.channels(scope), ["audit"]],
  );

export const useRemoveAlertChannel = (scope: AlertScope) =>
  useAlertAction((channel: string) =>
    done(
      api.DELETE("/api/v1/alerts/channels/{channel}", {
        params: { path: { channel }, query: scopeQuery(scope) },
      }),
    ),
  );

/** Turns a channel's error alerts (new, back and spiking errors) on or off. */
export const useSetAlertChannelErrors = (scope: AlertScope) =>
  useAlertAction(({ channel, errors }: { channel: string; errors: boolean }) =>
    body(
      api.PATCH("/api/v1/alerts/channels/{channel}", {
        params: { path: { channel }, query: scopeQuery(scope) },
        body: { errors },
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
