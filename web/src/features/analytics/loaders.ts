import { type QueryClient, queryOptions } from "@tanstack/react-query";
import { redirect } from "@tanstack/react-router";
import { api, body, list } from "../../api/client";
import { remembered } from "../../data/remembered";

// What analytics routes need before their views load: their search
// params and their loaders' queries. Route definitions are in the first
// bundle (only their components are split off), so this stays small and
// data.ts, which re-exports it, loads with the views.

/** The ranges the API names, ending now. */
export const statsRanges = ["24h", "7d", "30d", "90d", "12m"] as const;
/** The ranges the date picker names that the browser works out in its own
 * time zone: calendar days, months and years, and the site's whole life. */
export const calendarRanges = [
  "today",
  "yesterday",
  "month",
  "lastmonth",
  "year",
  "all",
] as const;
/** A range of its own: Unix ms from..to, to left out for now. */
export type CustomRange = `${number}..${number}` | `${number}..`;
/** A range as views query it: one the API names, or one of its own. */
export type StatsRange = (typeof statsRanges)[number] | CustomRange;
/** A range as the URL keeps it: also the picker's calendar ranges. */
export type PickedRange = StatsRange | (typeof calendarRanges)[number];

const presets: readonly PickedRange[] = [...statsRanges, ...calendarRanges];

/** Whether s is a range the URL may keep. */
const isPicked = (s: unknown): s is PickedRange =>
  typeof s === "string" &&
  (presets.includes(s as PickedRange) || /^\d+\.\.(\d+)?$/.test(s));

/**
 * A site's range last picked on this browser, 30d until one is: the
 * Analytics area's site pages and a service's Visitors view share it.
 * Only named ranges are remembered: a range of its own is a link's.
 */
export const siteRange = remembered("analytics.site.range", presets, "30d");

/** What a dashboard's overview is compared with, as the URL keeps it
 * (?cmp=): the range before it unless one of these. */
export const compares = ["year", "none"] as const;
export type CompareTo = (typeof compares)[number];

/** A filter as the API takes it: "dimension:op:value". */
export type Filter = {
  dimension: string;
  op: "is" | "is_not" | "contains";
  value: string;
};
export const filterParam = (f: Filter) => `${f.dimension}:${f.op}:${f.value}`;

/** Parses "dimension:op:value"; undefined for anything else. */
export function parseFilter(s: string): Filter | undefined {
  const [dimension, op, ...rest] = s.split(":");
  if (!dimension || (op !== "is" && op !== "is_not" && op !== "contains"))
    return;
  return { dimension, op, value: rest.join(":") };
}

export const analyticsKey = ["analytics"] as const;
const sitesKey = (project: string) => ["analytics", "sites", project] as const;

export const sitesQuery = (project: string) =>
  queryOptions({
    queryKey: sitesKey(project),
    queryFn: () =>
      list(
        api.GET("/api/v1/projects/{project}/sites", {
          params: { path: { project } },
        }),
      ),
  });

/** The ranges the organization's site list takes. */
export const orgSitesRanges = ["24h", "7d", "30d"] as const;

/** The site list's range last picked on this browser, 24h until one is. */
export const sitesRange = remembered("analytics.range", orgSitesRanges, "24h");
export type OrgSitesRange = (typeof orgSitesRanges)[number];

/**
 * The organization's sites with their numbers over a range, the range
 * before it and a series: the Analytics area's list, and (over 24h) the
 * service Overview's visitors line.
 */
export const orgSitesQuery = (range: OrgSitesRange = "24h") =>
  queryOptions({
    queryKey: [...orgSitesKey, range],
    queryFn: () =>
      list(api.GET("/api/v1/sites", { params: { query: { range } } })),
  });
export const orgSitesKey = ["analytics", "org-sites"] as const;

export const analyticsStatusQuery = () =>
  queryOptions({
    queryKey: ["analytics", "status"],
    queryFn: () => body(api.GET("/api/v1/analytics")),
  });

/** Tracing over OTLP and its trace store, for operators. */
export const tracingStatusQuery = () =>
  queryOptions({
    queryKey: ["analytics", "tracing"],
    queryFn: () => body(api.GET("/api/v1/tracing")),
  });

/** The org's defaults for new sites, over the platform's. */
export const orgAnalyticsDefaultsQuery = () =>
  queryOptions({
    queryKey: ["analytics", "defaults", "org"],
    queryFn: () => body(api.GET("/api/v1/org/analytics/defaults")),
  });

export const analyticsDefaultsQuery = () =>
  queryOptions({
    queryKey: ["analytics", "defaults"],
    queryFn: () => body(api.GET("/api/v1/analytics/defaults")),
  });

/** The search every analytics view shares: the site, range and filters. */
export type AnalyticsSearch = {
  site?: string;
  range?: PickedRange;
  cmp?: CompareTo;
  f?: string[];
};

/**
 * Reads the shared search from a URL's, dropping what isn't valid. Every
 * key is named, undefined when dropped: a route's search is its
 * validateSearch's result laid over the raw parameters, so a key left out
 * keeps its raw value.
 */
export const analyticsSearch = (
  s: Record<string, unknown>,
): AnalyticsSearch => ({
  site: typeof s.site === "string" ? s.site : undefined,
  range: isPicked(s.range) ? s.range : undefined,
  cmp: compares.includes(s.cmp as CompareTo) ? (s.cmp as CompareTo) : undefined,
  // One filter may come as a plain string (?f=country:is:NO), more as a list.
  f:
    Array.isArray(s.f) || typeof s.f === "string"
      ? [s.f]
          .flat()
          .filter((f): f is string => typeof f === "string" && !!parseFilter(f))
      : undefined,
});

/** The flags the Sessions view narrows to (?only=). */
export const sessionFlags = [
  "long",
  "bounced",
  "goal",
  "replay",
  "slow",
  "error",
] as const;
export type SessionFlag = (typeof sessionFlags)[number];

/** The device classes a view can narrow to (?device=). */
export const devices: readonly string[] = ["desktop", "mobile", "tablet"];

/** The vitals a view charts. */
export const vitals = ["lcp", "inp", "cls", "fcp", "ttfb"] as const;
export type Vital = (typeof vitals)[number];

/**
 * Redirects an old service analytics URL (…/web/analytics/vitals?site=…)
 * to its site's page in the Analytics area (ADR 0059): the site in its
 * search, or the first the service's hostnames count for; the area's list
 * without one. rest is the view below the site: "", "vitals", "funnels",
 * "replays" or "replays/<id>".
 */
export async function siteRedirect(
  queryClient: QueryClient,
  ref: { org: string; project: string; environment: string; service: string },
  search: Record<string, unknown>,
  rest: string,
): Promise<never> {
  const sites = await queryClient.ensureQueryData(sitesQuery(ref.project));
  const { site: picked, ...kept } = search;
  const site =
    sites.find((s) => s.name === picked) ??
    sites.find(
      (s) =>
        !s.archived &&
        s.environment === ref.environment &&
        (s.hostnames ?? []).some((h) => h.service === ref.service),
    );
  if (!site)
    throw redirect({ to: "/$org/analytics", params: { org: ref.org } });
  const params = { org: ref.org, project: ref.project, site: site.name };
  const [view, replay] = rest.split("/");
  if (view === "replays" && replay)
    throw redirect({
      to: "/$org/analytics/$project/$site/replays/$replay",
      params: { ...params, replay },
      search: kept,
    });
  const to =
    view === "vitals"
      ? "/$org/analytics/$project/$site/vitals"
      : view === "funnels"
        ? "/$org/analytics/$project/$site/funnels"
        : view === "replays"
          ? "/$org/analytics/$project/$site/replays"
          : "/$org/analytics/$project/$site";
  throw redirect({ to, params, search: kept });
}
