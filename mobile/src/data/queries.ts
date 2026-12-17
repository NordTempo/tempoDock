import { type QueryKey, useQueries } from "@tanstack/react-query";
import {
  type Account,
  useAccounts,
  usePlatformLogins,
} from "../api/accounts.ts";
import { ApiError, api, body, list } from "../api/client.ts";
import type {
  Alert,
  AuditEvent,
  ProjectOverview,
  QueueItem,
} from "../api/schema.ts";
import { isErrorAlert } from "../inbox/rank.ts";
import { today } from "../ui/format.ts";

/** A value with the account it came from, for its server label and links. */
export type From<T> = T & { account: Account };

const tag =
  <T>(account: Account) =>
  (items: T[]) =>
    items.map((item) => ({ ...item, account }));

/**
 * Query keys carry the account's key second, so live events from one
 * server refetch only its queries (src/data/live.ts).
 */
export const keyOf = (name: string, account: Account, ...rest: unknown[]) =>
  [name, account.key, ...rest] satisfies QueryKey;

/**
 * The result of one query per account, merged. `offline` says no account's
 * server could be reached; `updatedAt` is when the oldest data shown was
 * fetched (0 for none), and `fetching` that a refresh is under way.
 */
export type Merged<T> = {
  data: T[];
  pending: boolean;
  fetching: boolean;
  offline: boolean;
  updatedAt: number;
  failed: { account: Account; error: Error }[];
  refetch: () => Promise<unknown>;
};

const oldest = (times: number[]) => (times.length ? Math.min(...times) : 0);

const unreachable = (error: unknown) =>
  error instanceof ApiError && error.code === "unreachable";

// A platform login has no event stream, so its queries poll while shown.
const platformRefresh = 30_000;

function useEveryAccount<T>(
  name: string,
  fetch: (account: Account) => Promise<T[]>,
  { platform = false } = {},
): Merged<T> {
  const orgs = useAccounts() ?? [];
  const logins = usePlatformLogins() ?? [];
  const accounts = platform ? [...orgs, ...logins] : orgs;
  return useQueries({
    queries: accounts.map((account) => ({
      queryKey: keyOf(name, account),
      queryFn: () => fetch(account),
      refetchInterval: account.platform ? platformRefresh : undefined,
    })),
    combine: (results) => ({
      data: results.flatMap((r) => r.data ?? []),
      pending: results.some((r) => r.isPending),
      fetching: results.some((r) => r.isFetching),
      offline: results.length > 0 && results.every((r) => unreachable(r.error)),
      updatedAt: oldest(
        results.filter((r) => r.data).map((r) => r.dataUpdatedAt),
      ),
      failed: results.flatMap((r, i) => {
        const account = accounts[i];
        return r.error && account ? [{ account, error: r.error }] : [];
      }),
      refetch: () => Promise.all(results.map((r) => r.refetch())),
    }),
  });
}

const withErrors = <T extends Alert>(merged: Merged<T>, errors: boolean) =>
  errors
    ? merged
    : { ...merged, data: merged.data.filter((a) => !isErrorAlert(a)) };

/**
 * Every account's open alerts, and each platform login's, less error
 * alerts (isErrorAlert) unless `errors` asks for them: an alert's own
 * screen, which a push about one opens.
 */
export const useOpenAlerts = ({ errors = false } = {}) =>
  withErrors(
    useEveryAccount<From<Alert>>(
      "alerts",
      (account) =>
        list(
          api(account).GET("/api/v1/alerts", {
            params: { query: { platform: !!account.platform } },
          }),
        ).then(tag(account)),
      { platform: true },
    ),
    errors,
  );

/**
 * Every alert resolved today, on every account and platform login; error
 * alerts only with `errors`, as useOpenAlerts.
 */
export const useRecentlyResolved = ({ errors = false } = {}) =>
  withErrors(
    useEveryAccount<From<Alert>>(
      "resolved",
      async (account) => {
        const resolved: Alert[] = [];
        const since = new Date(new Date().setHours(0, 0, 0, 0)).toISOString();
        const limit = 500;
        let before: number | undefined;
        for (;;) {
          const page = await list(
            api(account).GET("/api/v1/alerts", {
              params: {
                query: {
                  platform: !!account.platform,
                  resolved_since: since,
                  limit,
                  before,
                },
              },
            }),
          );
          // A server without resolved_since sends its open alerts, once.
          resolved.push(...page.filter((a) => a.resolved_at));
          const last = page.at(-1);
          if (!last || page.length < limit || last.id >= (before ?? Infinity))
            break;
          before = last.id;
        }
        return tag<Alert>(account)(resolved);
      },
      { platform: true },
    ),
    errors,
  );

/** Every deploy today on every account, paging back through the audit log. */
export const useDeploysToday = () =>
  useEveryAccount<From<AuditEvent>>("deploys", async (account) => {
    const deploys: AuditEvent[] = [];
    let before: number | undefined;
    for (;;) {
      const page = await list(
        api(account).GET("/api/v1/audit", {
          params: { query: { action: "release.deploy", limit: 100, before } },
        }),
      );
      const fresh = page.filter((e) => today(e.created_at));
      deploys.push(...fresh);
      const last = page.at(-1);
      if (!last || fresh.length < page.length) break;
      before = last.id;
    }
    return tag<AuditEvent>(account)(deploys);
  });

/** Releases building, waiting to build, or deploying, on every account. */
export const useRunning = () =>
  useEveryAccount<From<QueueItem>>("queue", async (account) => {
    const queue = await body(api(account).GET("/api/v1/deploy-queue"));
    const items = [
      ...(queue.deploying ?? []),
      ...(queue.builders ?? []).flatMap((b) => [
        ...(b.running ?? []),
        ...(b.building ? [b.building] : []),
        ...(b.waiting ?? []),
      ]),
    ];
    const seen = new Set<string>();
    const fresh = (i: QueueItem) => {
      const key = `${i.project}/${i.environment}/${i.service}/${i.release}`;
      return !seen.has(key) && !!seen.add(key);
    };
    return tag<QueueItem>(account)(items.filter((i) => !i.hidden && fresh(i)));
  });

/** The latest audit events of every account. */
export const useActivity = () =>
  useEveryAccount<From<AuditEvent>>("audit", (account) =>
    list(
      api(account).GET("/api/v1/audit", { params: { query: { limit: 100 } } }),
    ).then(tag(account)),
  );

/** Every project's overview (environments and services) on every account. */
export const useOverviews = () =>
  useEveryAccount<From<ProjectOverview>>("overviews", async (account) => {
    const client = api(account);
    const projects = await list(client.GET("/api/v1/projects"));
    const overviews = await Promise.all(
      projects.map((p) =>
        body(
          client.GET("/api/v1/projects/{project}/overview", {
            params: { path: { project: p.name } },
          }),
        ),
      ),
    );
    return tag<ProjectOverview>(account)(overviews);
  });
