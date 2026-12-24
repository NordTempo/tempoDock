import { queryOptions } from "@tanstack/react-query";
import { api, body } from "../api/client";
import type { components } from "../api/schema";
import { servicePath } from "./queries";
import type { ServiceRef } from "./types";

// Traces (ADR 0075): a service's list and one trace, read when a view

type Schemas = components["schemas"];
export type TraceSummary = Schemas["TraceSummary"];
export type TraceSpan = Schemas["TraceSpan"];
/** The API's list and trace, their arrays never null. */
export type TraceList = Schemas["TraceList"] & { traces: TraceSummary[] };
export type Trace = Schemas["Trace"] & { spans: TraceSpan[] };

/** What a list shows; the API's query parameters. */
export type TraceFilter = {
  /** From and up to when (RFC 3339); without until, now. */
  since?: string;
  until?: string;
  errors?: boolean;
  slowest?: boolean;
  route?: string;
  /** One release, by number. */
  release?: number;
  /** The calls the service made to this site, instead of what entered it. */
  host?: string;
  /** With host: only those answered 403 or 429. */
  refused?: boolean;
  limit?: number;
};

export const traceKeys = {
  list: (s: ServiceRef, f: TraceFilter) =>
    [
      "project",
      s.project,
      "env",
      s.environment,
      "service",
      s.service,
      "traces",
      f,
    ] as const,
  trace: (s: ServiceRef, id: string) =>
    [
      "project",
      s.project,
      "env",
      s.environment,
      "service",
      s.service,
      "trace",
      id,
    ] as const,
};

export const tracesQuery = (ref: ServiceRef, f: TraceFilter) =>
  queryOptions({
    queryKey: traceKeys.list(ref, f),
    queryFn: async (): Promise<TraceList> => {
      const l = await body(
        api.GET(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/traces",
          {
            params: {
              path: servicePath(ref),
              query: {
                since: f.since,
                until: f.until,
                errors: f.errors || undefined,
                slowest: f.slowest || undefined,
                route: f.route || undefined,
                release: f.release || undefined,
                host: f.host,
                refused: f.refused || undefined,
                limit: f.limit,
              },
            },
          },
        ),
      );
      return { ...l, traces: l.traces ?? [] };
    },
    staleTime: 30_000,
  });

/** One trace; at (a list row's start) makes finding it quick. */
export const traceQuery = (ref: ServiceRef, id: string, at?: string) =>
  queryOptions({
    queryKey: traceKeys.trace(ref, id),
    queryFn: async (): Promise<Trace> => {
      const t = await body(
        api.GET(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/traces/{trace}",
          {
            params: { path: { ...servicePath(ref), trace: id }, query: { at } },
          },
        ),
      );
      return { ...t, spans: t.spans ?? [] };
    },
    staleTime: 60_000,
  });
