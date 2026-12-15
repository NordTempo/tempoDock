import {
  queryOptions,
  useQuery,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { api, body } from "../../api/client";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";

// Error issues (ADR 0062): errors grouped by fingerprint from the browser

type Schemas = components["schemas"];
export type ErrorIssue = Schemas["ErrorIssue"];
export type ErrorFacet = Schemas["ErrorFacet"];
export type ErrorState = ErrorIssue["state"];

/** What the list shows: one project, environment or service, or all. */
export type ErrorFilter = {
  project?: string;
  environment?: string;
  service?: string;
  /** Resolved issues too. */
  all?: boolean;
};

export const errorKeys = {
  all: ["errors"] as const,
  list: (f: ErrorFilter) => ["errors", "list", f] as const,
  issue: (id: number) => ["errors", "issue", id] as const,
};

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
              state: f.all ? "all" : "open",
            },
          },
        }),
      ),
  });

export const useErrors = (f: ErrorFilter) =>
  useSuspenseQuery(errorsQuery(f)).data;

/** One issue with its latest sample, loaded when it is opened. */
export const useErrorIssue = (id: number | undefined) =>
  useQuery({
    queryKey: errorKeys.issue(id ?? 0),
    queryFn: () =>
      body(
        api.GET("/api/v1/errors/{id}", {
          params: { path: { id: id ?? 0 } },
        }),
      ),
    enabled: id !== undefined,
  });

export const useResolveError = () =>
  useAction(
    (id: number) =>
      body(
        api.POST("/api/v1/errors/{id}/resolve", { params: { path: { id } } }),
      ),
    () => [errorKeys.all, ["audit"]],
    (_id, issue) => `Resolved ${issue.title}`,
  );

/** Ignore an issue for good (ignore true), or stop ignoring it. */
export const useIgnoreError = () =>
  useAction(
    ({ id, ignore }: { id: number; ignore: boolean }) =>
      body(
        ignore
          ? api.POST("/api/v1/errors/{id}/ignore", { params: { path: { id } } })
          : api.DELETE("/api/v1/errors/{id}/ignore", {
              params: { path: { id } },
            }),
      ),
    () => [errorKeys.all, ["audit"]],
    ({ ignore }, issue) =>
      `${ignore ? "Ignored" : "No longer ignoring"} ${issue.title}`,
  );
