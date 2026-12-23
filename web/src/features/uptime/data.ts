import { type QueryClient, queryOptions } from "@tanstack/react-query";
import { api, body, done, list } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";
import { keys, servicePath } from "../../data/queries";
import type { ServiceRef } from "../../data/types";

// A service's uptime checks (ADR 0055): URLs on its domains probed from

type Schema = components["schemas"]["UptimeCheck"];
/** A check, with the lists the API may send as null as arrays. */
export type UptimeCheck = Omit<Schema, "series" | "incidents" | "history"> & {
  series: NonNullable<Schema["series"]>;
  incidents: NonNullable<Schema["incidents"]>;
  history: NonNullable<Schema["history"]>;
};
export type NewUptimeCheck = components["schemas"]["AddUptimeCheckRequest"];
type UptimeUpdate = components["schemas"]["UptimeUpdate"];
type UptimeCheckPatch = components["schemas"]["UpdateUptimeCheckRequest"];

/** The settings the Advanced section holds, as the API takes them. */
export type DownSettings = Required<
  Pick<
    components["schemas"]["AddUptimeCheckRequest"],
    | "timeout_seconds"
    | "failures_before_down"
    | "retry_seconds"
    | "slow_ms"
    | "confirm_elsewhere"
  >
>;

/** A new check's settings by default, as the API's. */
export const defaultDown: DownSettings = {
  timeout_seconds: 10,
  failures_before_down: 3,
  retry_seconds: 20,
  slow_ms: 0,
  confirm_elsewhere: true,
};

/** A check's current down settings. */
export const downOf = (c: DownSettings): DownSettings => ({
  timeout_seconds: c.timeout_seconds,
  failures_before_down: c.failures_before_down,
  retry_seconds: c.retry_seconds,
  slow_ms: c.slow_ms,
  confirm_elsewhere: c.confirm_elsewhere,
});

/** The CLI flags for settings that differ from base. */
export function downFlags(s: DownSettings, base: DownSettings = defaultDown) {
  return [
    s.timeout_seconds !== base.timeout_seconds &&
      `--timeout ${s.timeout_seconds}s`,
    s.failures_before_down !== base.failures_before_down &&
      `--failures ${s.failures_before_down}`,
    s.retry_seconds !== base.retry_seconds && `--retry ${s.retry_seconds}s`,
    s.slow_ms !== base.slow_ms && `--slow ${s.slow_ms}ms`,
    s.confirm_elsewhere !== base.confirm_elsewhere &&
      `--confirm=${s.confirm_elsewhere}`,
  ].filter((f) => f !== false);
}

const path =
  "/api/v1/projects/{project}/environments/{environment}/services/{service}/uptime-checks";

/** Under the service, so uptime.* audit events refetch it. */
export const uptimeKey = (ref: ServiceRef) => [...keys.service(ref), "uptime"];

export const uptimeChecks = (ref: ServiceRef) =>
  queryOptions({
    queryKey: uptimeKey(ref),
    queryFn: () =>
      list(api.GET(path, { params: { path: servicePath(ref) } })).then(
        (checks): UptimeCheck[] =>
          checks.map((c) => ({
            ...c,
            series: c.series ?? [],
            incidents: c.incidents ?? [],
            history: c.history ?? [],
          })),
      ),
  });

export const useAddUptimeCheck = (ref: ServiceRef) =>
  useAction(
    (req: NewUptimeCheck) =>
      body(api.POST(path, { params: { path: servicePath(ref) }, body: req })),
    () => [uptimeKey(ref), keys.overview(ref.project)],
  );

/** The verified domains without a check, and the limit in the way, if any. */
export const uncheckedDomains = (ref: ServiceRef) =>
  queryOptions({
    queryKey: [...uptimeKey(ref), "unchecked"],
    staleTime: 0,
    queryFn: () =>
      body(
        api.GET(`${path}/domains` as const, {
          params: { path: servicePath(ref) },
        }),
      ).then((d) => ({ ...d, hostnames: d.hostnames ?? [] })),
  });

/** Checks the verified domains without a check, as many as fit. */
export const useCheckDomains = (ref: ServiceRef) =>
  useAction(
    () =>
      list(
        api.POST(`${path}/domains` as const, {
          params: { path: servicePath(ref) },
        }),
      ),
    () => [uptimeKey(ref), keys.overview(ref.project)],
  );

/** Changes a check's settings in place. */
export const useUpdateUptimeCheck = (ref: ServiceRef) =>
  useAction(
    ({ id, ...patch }: { id: number } & UptimeCheckPatch) =>
      body(
        api.PATCH(`${path}/{id}` as const, {
          params: { path: { ...servicePath(ref), id } },
          body: patch,
        }),
      ),
    () => [uptimeKey(ref)],
  );

export const useRemoveUptimeCheck = (ref: ServiceRef) =>
  useAction(
    (id: number) =>
      done(
        api.DELETE(`${path}/{id}` as const, {
          params: { path: { ...servicePath(ref), id } },
        }),
      ),
    () => [uptimeKey(ref), keys.overview(ref.project)],
  );

/**
 * A check went up or down: patch its state and last probe into the list;
 * a blip or probe problem (history) refetches it. Returns the service's
 * state as the overview sums it up: down while any check is.
 */
export function applyUptimeEvent(
  queryClient: QueryClient,
  ref: ServiceRef,
  update: UptimeUpdate,
): UptimeUpdate["state"] {
  if (update.history)
    void queryClient.invalidateQueries({ queryKey: uptimeKey(ref) });
  const checks = queryClient.setQueryData<UptimeCheck[]>(
    uptimeKey(ref),
    (list) =>
      list?.map((c) =>
        c.id === update.id
          ? {
              ...c,
              state: update.state,
              last_probe: update.last_probe ?? c.last_probe,
            }
          : c,
      ),
  );
  return update.state === "down" || checks?.some((c) => c.state === "down")
    ? "down"
    : update.state;
}

/** The `dock uptime add` line for a new check. */
export function addCli(ref: ServiceRef, req: NewUptimeCheck) {
  const flags = [
    req.expect_status && req.expect_status !== "200"
      ? `--status ${req.expect_status}`
      : "",
    req.interval_seconds && req.interval_seconds !== 60
      ? `--interval ${req.interval_seconds}s`
      : "",
    ...downFlags({ ...defaultDown, ...req }),
  ].filter(Boolean);
  return `dock uptime add ${req.url || "<url>"} ${flags.join(" ")}${flags.length ? " " : ""}-s ${ref.service} -e ${ref.environment}`;
}
