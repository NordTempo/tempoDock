import { queryOptions } from "@tanstack/react-query";
import { api, body } from "../api/client";
import type { components } from "../api/schema";
import { servicePath } from "./queries";
import type { ServiceRef, TrafficRange } from "./types";

type Schemas = components["schemas"];
export type OutgoingPoint = Schemas["OutgoingPoint"];
type List<T> = NonNullable<T>;
/** A site a service calls; its lines are requests per `line_seconds`. */
export type OutgoingHost = Omit<
  Schemas["OutgoingHost"],
  "line" | "refused_line"
> & { line: number[]; refused_line: number[] };
export type Outgoing = Omit<
  Schemas["ServiceOutgoing"],
  "points" | "hosts" | "answers" | "paths"
> & {
  points: OutgoingPoint[];
  hosts: OutgoingHost[];
  answers: List<Schemas["ServiceOutgoing"]["answers"]>;
  paths: List<Schemas["ServiceOutgoing"]["paths"]>;
};

/** What to read: `ms` back from now, or from `from` to `to`; one host or all. */
export type OutgoingFilter = {
  range: TrafficRange;
  ms: number;
  from?: number;
  to?: number;
  host?: string;
};

/** Every outgoingQuery of a service. */
export const outgoingKey = (s: ServiceRef) =>
  ["stats", "outgoing", s.project, s.environment, s.service] as const;

/** Whether an outgoingQuery's filter picks a stretch whose counts are all in. */
export const outgoingEnded = (filter: unknown) =>
  typeof filter === "object" &&
  filter !== null &&
  "to" in filter &&
  typeof filter.to === "number" &&
  filter.to < Date.now() - 2 * 60_000;

/**
 * The requests a service makes to other sites (ADR
 * 2026-12-23-outgoing-requests). An open one is asked again when the
 * service's usage arrives, once a minute (live.ts).
 */
export const outgoingQuery = (ref: ServiceRef, f: OutgoingFilter) =>
  queryOptions({
    queryKey: [...outgoingKey(ref), f] as const,
    queryFn: async (): Promise<Outgoing> => {
      const o = await body(
        api.GET(
          "/api/v1/projects/{project}/environments/{environment}/services/{service}/outgoing",
          {
            params: {
              path: servicePath(ref),
              query: {
                range: f.range,
                since: new Date(f.from ?? Date.now() - f.ms).toISOString(),
                until: f.to ? new Date(f.to).toISOString() : undefined,
                host: f.host,
              },
            },
          },
        ),
      );
      return {
        ...o,
        points: o.points ?? [],
        hosts: (o.hosts ?? []).map((h) => ({
          ...h,
          line: h.line ?? [],
          refused_line: h.refused_line ?? [],
        })),
        answers: o.answers ?? [],
        paths: o.paths ?? [],
      };
    },
    staleTime: 60_000,
  });
