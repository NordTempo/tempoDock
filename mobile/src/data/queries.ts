import { type QueryKey, useQueries } from "@tanstack/react-query";
import { type Account, useAccounts } from "../api/accounts.ts";
import { api, body, list } from "../api/client.ts";
import type {
  Alert,
  AuditEvent,
  ProjectOverview,
  QueueItem,
} from "../api/schema.ts";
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

/** The result of one query per account, merged. */
export type Merged<T> = {
  data: T[];
  pending: boolean;
  failed: { account: Account; error: Error }[];
  refetch: () => Promise<unknown>;
};

function useEveryAccount<T>(
  name: string,
  fetch: (account: Account) => Promise<T[]>,
): Merged<T> {
  const accounts = useAccounts() ?? [];
  return useQueries({
    queries: accounts.map((account) => ({
      queryKey: keyOf(name, account),
      queryFn: () => fetch(account),
    })),
    combine: (results) => ({
      data: results.flatMap((r) => r.data ?? []),
      pending: results.some((r) => r.isPending),
      failed: results.flatMap((r, i) => {
        const account = accounts[i];
        return r.error && account ? [{ account, error: r.error }] : [];
      }),
      refetch: () => Promise.all(results.map((r) => r.refetch())),
    }),
  });
}

/** Every account's open alerts. */
export const useOpenAlerts = () =>
  useEveryAccount<From<Alert>>("alerts", (account) =>
    list(api(account).GET("/api/v1/alerts")).then(tag(account)),
  );

/**
 * Pages back through a newest-first list by ID until a page holds nothing
 * `keep` wants (or `pages` pages), keeping what it wants.
 */
async function pageBack<T extends { id: number }>(
  page: (before: number | undefined) => Promise<T[]>,
  keep: (item: T) => boolean,
  pages = 5,
) {
  const kept: T[] = [];
  let before: number | undefined;
  for (let i = 0; i < pages; i++) {
    const items = await page(before);
    const wanted = items.filter(keep);
    kept.push(...wanted);
    const last = items.at(-1);
    if (!last || !wanted.length) break;
    before = last.id;
  }
  return kept;
}

/** Alerts resolved today. */
export const useResolvedToday = () =>
  useEveryAccount<From<Alert>>("resolved", (account) =>
    pageBack(
      (before) =>
        list(
          api(account).GET("/api/v1/alerts", {
            params: { query: { all: true, limit: 100, before } },
          }),
        ),
      (a) => !!a.resolved_at && today(a.resolved_at),
    ).then(tag(account)),
  );

/** Today's deploys on every account. */
export const useDeploysToday = () =>
  useEveryAccount<From<AuditEvent>>("deploys", (account) =>
    pageBack(
      (before) =>
        list(
          api(account).GET("/api/v1/audit", {
            params: {
              query: { action: "release.deploy", limit: 100, before },
            },
          }),
        ),
      (e) => today(e.created_at),
      20,
    ).then(tag(account)),
  );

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
