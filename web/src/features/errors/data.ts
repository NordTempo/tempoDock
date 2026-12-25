import {
  queryOptions,
  useQuery,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";
import { type NoticeAction, notify } from "../../ui/notice";

// Error issues (ADR 0062): errors grouped by fingerprint from the browser

type Schemas = components["schemas"];
export type ErrorIssue = Schemas["ErrorIssue"];
export type ErrorFacet = Schemas["ErrorFacet"];
export type ErrorState = ErrorIssue["state"];
export type ErrorIssueDetail = Schemas["ErrorIssueDetail"];
export type ErrorList = Schemas["ErrorList"];

/** What the list shows: one project, environment or service, or all. */
export type ErrorFilter = {
  project?: string;
  environment?: string;
  service?: string;
  /** Resolved issues too. */
  all?: boolean;
  /** Only the resolved and ignored issues. */
  state?: "resolved";
  /**
   * Marks the issues that changed since then and adds the releases that
   * went live since: "seen" for your seen time, or an RFC 3339 time.
   */
  since?: string;
};

export const errorKeys = {
  all: ["errors"] as const,
  list: (f: ErrorFilter) => ["errors", "list", f] as const,
  changes: ["errors", "changes"] as const,
  issue: (id: number) => ["errors", "issue", id] as const,
  site: (project: string, site: string, group: string) =>
    ["errors", "site", project, site, group] as const,
};

/** A list of issues; its facets come only with `since`, for the org's picker. */
export const errorsQuery = (f: ErrorFilter) =>
  queryOptions({
    queryKey: errorKeys.list(f),
    queryFn: () =>
      body(
        api.GET("/api/v1/errors", {
          params: {
            query: {
              project: f.project,
              environment: f.environment,
              service: f.service,
              state: f.state ?? (f.all ? "all" : "open"),
              since: f.since,
              facets: !!f.since,
            },
          },
        }),
      ),
  });

export const useErrors = (f: ErrorFilter) =>
  useSuspenseQuery(errorsQuery(f)).data;

/** How many issues are open on a service; undefined until known, or unless `on`. */
export const useErrorCount = (f: ErrorFilter, on: boolean) =>
  useQuery({ ...errorsQuery(f), enabled: on }).data?.issues?.length;

/** How many open issues changed since you last looked, as the nav says. */
export const errorChangesQuery = queryOptions({
  queryKey: errorKeys.changes,
  queryFn: () => body(api.GET("/api/v1/errors/changes")),
});

/**
 * Moves your seen time to now: the nav's count goes to 0, and the next
 * visit asks for what changed from here.
 */
export const useMarkErrorsSeen = () =>
  useAction(
    () => body(api.POST("/api/v1/errors/seen")),
    () => [errorKeys.changes, errorKeys.list({ since: "seen" })],
  );

/** One issue with its sample, its week an hour a bar and its releases. */
export const errorIssueQuery = (id: number) =>
  queryOptions({
    queryKey: errorKeys.issue(id),
    queryFn: () =>
      body(api.GET("/api/v1/errors/{id}", { params: { path: { id } } })),
  });

/**
 * A browser error's week on its site: pages, browsers, devices and the
 * latest visits with their replays. Only for an issue with a site.
 */
export const useSiteError = (
  project: string,
  site: string | undefined,
  group: string | undefined,
) =>
  useQuery({
    queryKey: errorKeys.site(project, site ?? "", group ?? ""),
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/errors/{group}", {
          params: {
            path: { project, site: site ?? "", group: group ?? "" },
            query: { range: "7d" },
          },
        }),
      ),
    enabled: !!site && !!group,
  });

/** Open a fixed or hidden issue again. */
export const useReopenError = () =>
  useAction(
    (id: number) =>
      body(
        api.DELETE("/api/v1/errors/{id}/resolve", { params: { path: { id } } }),
      ),
    () => [errorKeys.all, ["audit"]],
    () => "Open again",
  );

function useUndo() {
  const reopen = useReopenError();
  return (id: number): NoticeAction => ({
    label: "Undo",
    run: () =>
      reopen
        .mutateAsync(id)
        .catch((e: Error) => notify(`Not undone: ${e.message}`, "fail")),
  });
}

/** Mark an issue fixed; the notice offers Undo. */
export function useResolveError() {
  const undo = useUndo();
  return useAction(
    (id: number) =>
      body(
        api.POST("/api/v1/errors/{id}/resolve", { params: { path: { id } } }),
      ),
    () => [errorKeys.all, ["audit"]],
    (id) => ["Marked fixed", "ok", undo(id)],
  );
}

/** How long to ignore an issue: a time, more errors, a spike, or none for good. */
export type IgnoreUntil = Schemas["IgnoreErrorRequest"];

/**
 * Hide an issue until `until` says, or for good; the notice says `how`
 * ("Hidden until it spikes") and offers Undo.
 */
export function useIgnoreError() {
  const undo = useUndo();
  return useAction(
    ({ id, until }: { id: number; until: IgnoreUntil; how: string }) =>
      body(
        api.POST("/api/v1/errors/{id}/ignore", {
          params: { path: { id } },
          body: until,
        }),
      ),
    () => [errorKeys.all, ["audit"]],
    ({ id, how }) => [`Hidden ${how}`, "ok", undo(id)],
  );
}
