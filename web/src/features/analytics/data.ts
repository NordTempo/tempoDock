import {
  infiniteQueryOptions,
  keepPreviousData,
  type QueryKey,
  queryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useState } from "react";
import { api, body, done, list, withOrg } from "../../api/client";
import { useEventStream } from "../../api/events";
import type { components } from "../../api/schema";
import { useAction } from "../../data/mutations";
import { keys, servicePath } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { frames } from "../data/ndjson";
import { usePageVisible } from "../stats/live";
import {
  type AnalyticsSearch,
  analyticsKey,
  type CompareTo,
  type Filter,
  filterParam,
  type PickedRange,
  type SessionFlag,
  type StatsRange,
  type Vital,
} from "./loaders";

export {
  type AnalyticsSearch,
  analyticsDefaultsQuery,
  analyticsKey,
  analyticsSearch,
  analyticsStatusQuery,
  type CompareTo,
  type Filter,
  filterParam,
  orgAnalyticsDefaultsQuery,
  type PickedRange,
  parseFilter,
  type SessionFlag,
  type StatsRange,
  sessionFlags,
  siteRange,
  sitesQuery,
  statsRanges,
  tracingStatusQuery,
  type Vital,
  vitals,
} from "./loaders";

import { rangeQuery } from "./ranges";

// Dock Analytics (ADR 0037): sites, their dashboards and settings, the
// install's defaults and the analytics server. analytics.* audit events
// refetch the site's or the project's keys (data/live.ts relies on the
// ["analytics", view, project, site, ...] order); dashboards don't update
// by themselves, only the live view does, over its own stream.

type Schemas = components["schemas"];
export type Site = Schemas["Site"];
export type SiteStats = Schemas["SiteStats"];
export type SiteMarker = Schemas["SiteMarker"];
export type SiteOutage = Schemas["SiteOutage"];
export type SiteReleases = Schemas["SiteReleases"];
export type SiteRelease = Schemas["SiteRelease"];
export type ReleaseCounts = Schemas["ReleaseCounts"];
export type SiteSettings = Schemas["SiteSettings"];
export type SiteLive = Schemas["SiteLive"];
export type AnalyticsRow = Schemas["AnalyticsRow"];
export type AnalyticsStatus = Schemas["AnalyticsStatus"];

/**
 * A site's dashboard for a range and filters, its overview compared with
 * the range before (or what cmp says).
 */
export const siteStatsQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
  cmp?: CompareTo,
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "stats",
      project,
      site,
      range,
      filters.map(filterParam),
      cmp,
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/stats", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              compare: cmp,
            },
          },
        }),
      ),
    // Changing the range or a filter keeps the old numbers up meanwhile;
    // changing the comparison doesn't, as they'd show under its new label.
    placeholderData: (prev, q) => (q?.queryKey[6] === cmp ? prev : undefined),
  });

/**
 * One dimension's top values, for a panel tab the dashboard doesn't load
 * (exit pages, cities, ...). Loads when the tab is shown.
 */
/**
 * The site's releases and outages in [from, to), for the date picker's
 * calendar, and its latest releases.
 */
export const siteCalendarQuery = (
  project: string,
  site: string,
  from: number,
  to: number,
) =>
  queryOptions({
    queryKey: ["analytics", "calendar", project, site, from, to],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/calendar", {
          params: { path: { project, site }, query: { from, to } },
        }),
      ),
  });

/** How each of the latest releases changed the site's visits (ADR 0119). */
export const siteReleasesQuery = (project: string, site: string) =>
  queryOptions({
    queryKey: ["analytics", "releases", project, site],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/releases", {
          params: { path: { project, site } },
        }),
      ),
  });

export const useBreakdown = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
  dimension: string,
  enabled: boolean,
  /** How many values: a panel's 10, or every country for the globe. */
  limit = 10,
) =>
  useQuery({
    queryKey: [
      "analytics",
      "breakdown",
      project,
      site,
      range,
      filters.map(filterParam),
      dimension,
      limit,
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/breakdown", {
          params: {
            path: { project, site },
            query: {
              dimension,
              ...rangeQuery(range),
              limit,
              filter: filters.map(filterParam),
            },
          },
        }),
      ).then((b) => b.rows),
    enabled,
  });

export type Place = Schemas["Place"];
export type Route = Schemas["Route"];
export type SiteServer = Schemas["SiteServer"];

/** An analytics mutation: refetches analytics, the audit log and `also`. */
const useAnalyticsAction = <Vars, Data>(
  mutationFn: (vars: Vars) => Promise<Data>,
  also: QueryKey[] = [],
) => useAction(mutationFn, () => [analyticsKey, ["audit"], ...also]);

/** Turns counting on for a service (ADR 0104): its site, new or brought back. */
export const useCountVisits = () =>
  useAnalyticsAction((ref: ServiceRef) =>
    body(
      api.PUT(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/analytics",
        { params: { path: servicePath(ref) } },
      ),
    ),
  );

/** Turns counting off for a service: its site is archived with its history. */
export const useStopCounting = () =>
  useAnalyticsAction((ref: ServiceRef) =>
    done(
      api.DELETE(
        "/api/v1/projects/{project}/environments/{environment}/services/{service}/analytics",
        { params: { path: servicePath(ref) } },
      ),
    ),
  );

/** Hands a site and its history to another service of the project. */
export const useMoveSite = () =>
  useAnalyticsAction(
    ({
      project,
      site,
      to,
    }: {
      project: string;
      site: string;
      to: Schemas["MoveSiteRequest"];
    }) =>
      body(
        api.POST("/api/v1/projects/{project}/sites/{site}/move", {
          params: { path: { project, site } },
          body: to,
        }),
      ),
  );

export const useUpdateSite = () =>
  useAnalyticsAction(
    ({
      project,
      site,
      change,
    }: {
      project: string;
      site: string;
      change: Schemas["UpdateSiteRequest"];
    }) =>
      body(
        api.PATCH("/api/v1/projects/{project}/sites/{site}", {
          params: { path: { project, site } },
          body: change,
        }),
      ),
  );

export const useSetDefaults = () =>
  useAnalyticsAction((change: Schemas["UpdateSiteRequest"]) =>
    body(api.PATCH("/api/v1/analytics/defaults", { body: change })),
  );

/** The org's defaults for its new sites (its admins). */
export const useSetOrgDefaults = () =>
  useAnalyticsAction((change: Schemas["UpdateSiteRequest"]) =>
    body(api.PATCH("/api/v1/org/analytics/defaults", { body: change })),
  );

// Servers show which one runs the store.
export const useSetAnalyticsServer = () =>
  useAnalyticsAction(
    (move: { server: string; start_empty?: boolean }) =>
      body(api.PUT("/api/v1/analytics/server", { body: move })),
    [keys.servers],
  );

/** Turns tracing on or off (off removes the trace store's spans). */
export const useSetTracing = () =>
  useAnalyticsAction((enabled: boolean) =>
    body(api.PUT("/api/v1/tracing", { body: { enabled } })),
  );

/** Rotates the trace key: every trace ingest token minted before stops. */
export const useRotateTraceKey = () =>
  useAnalyticsAction(() => body(api.POST("/api/v1/tracing/rotate-key")));

/**
 * A site's live view while the browser tab is visible: the daemon watches
 * the site only while a view is open (ADR 0037). null until the first view
 * arrives; lost when the stream failed.
 */
export function useSiteLive(project: string, site: string) {
  const visible = usePageVisible();
  const client = useQueryClient();
  const [view, setView] = useState<{ site: string; live: SiteLive } | null>(
    null,
  );
  // A failed stream stays closed for its site until the tab is hidden and
  // shown again; another site gets its own try.
  const [failed, setFailed] = useState<{ site: string; error: string } | null>(
    null,
  );
  const lost = failed?.site === site ? failed.error : null;
  // A hidden tab forgets the failure: showing it again opens a new stream.
  if (!visible && failed) setFailed(null);
  useEventStream<SiteLive>(
    visible && !lost
      ? `/api/v1/projects/${encodeURIComponent(project)}/sites/${encodeURIComponent(site)}/live`
      : null,
    ["live"],
    (_, live) => {
      setView({ site, live });
      // An event on the live stream means the script works.
      const at = live.recent?.[0]?.at;
      if (at) {
        client.setQueryData<SiteTracking>(
          siteTrackingQuery(project, site).queryKey,
          (old) =>
            old && old.state !== "active"
              ? { ...old, state: "active", last_event_at: at, check_due: false }
              : old,
        );
      }
    },
    {
      onClose: (error) =>
        setFailed({ site, error: error ?? "the live view ended" }),
    },
  );
  return {
    live: view?.site === site ? view.live : null,
    lost,
    paused: !visible,
  };
}

export type ReplayDetail = Schemas["ReplayDetail"];

/** One session replay: its page loads and timeline. */
export const replayQuery = (project: string, site: string, replay: string) =>
  queryOptions({
    queryKey: ["analytics", "replay", project, site, replay],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/replays/{replay}", {
          params: { path: { project, site, replay } },
        }),
      ),
    staleTime: Number.POSITIVE_INFINITY,
  });

/** An rrweb event as the recorder sent it. */
export type RecordedEvent = { type: number; timestamp: number; data: unknown };

/** Where a replay loads a site's images and fonts, with the org (replayAssets). */
export const siteAssetPath = (project: string, site: string) =>
  withOrg(
    `/api/v1/projects/${encodeURIComponent(project)}/sites/${encodeURIComponent(site)}/asset`,
  );

/**
 * A replay's recording: every page load's rrweb events, their times moved
 * to the server's clock (each page load's own skew), oldest first. The
 * API streams JSON lines, a {"segment": id} line before each page load's
 * chunks; fetching it is audited, once per call. Lines are parsed as they
 * arrive and events are shifted in place, so the peak is the parsed
 * events plus one line, not the whole body and a copy of every event.
 */
export async function loadRecording(
  project: string,
  site: string,
  replay: ReplayDetail,
  signal: AbortSignal,
): Promise<RecordedEvent[]> {
  const path = `/api/v1/projects/${encodeURIComponent(project)}/sites/${encodeURIComponent(site)}/replays/${encodeURIComponent(replay.id)}/events`;
  const res = await fetch(withOrg(path), { credentials: "include", signal });
  if (!res.ok) throw new Error((await res.text()) || res.statusText);
  if (!res.body) return [];
  const skews = new Map(
    (replay.segment_list ?? []).map((s) => [s.id, s.skew_ms]),
  );
  const events: RecordedEvent[] = [];
  let skew = 0;
  let last = Number.NEGATIVE_INFINITY;
  let ordered = true;
  for await (const v of frames<unknown>(res.body)) {
    if (Array.isArray(v)) {
      for (const e of v as RecordedEvent[]) {
        e.timestamp += skew;
        if (e.timestamp < last) ordered = false;
        last = e.timestamp;
        events.push(e);
      }
    } else if (v && typeof v === "object" && "segment" in v) {
      skew = skews.get(String(v.segment)) ?? 0;
    }
  }
  // A page load is recorded in time order and its skew moves all of it,
  // so the events are a few sorted runs, usually one: sorting (TimSort,
  // which merges runs) is needed only where page loads overlap.
  return ordered ? events : events.sort((a, b) => a.timestamp - b.timestamp);
}

/** A change a view makes to the shared search. */
export type AnalyticsChange = {
  site?: string;
  range?: PickedRange;
  /** null compares with the range before again. */
  cmp?: CompareTo | null;
  filters?: Filter[];
};

/**
 * s with change applied. A picked range stays in the URL, the default
 * too, so a shared link shows it whatever the reader picked last; no
 * filters leave it.
 */
export function applyChange<S extends AnalyticsSearch>(
  s: S,
  change: AnalyticsChange,
): S {
  const next = { ...s };
  if ("site" in change) next.site = change.site;
  if (change.range) next.range = change.range;
  if (change.cmp !== undefined) next.cmp = change.cmp ?? undefined;
  if (change.filters)
    next.f = change.filters.length
      ? change.filters.map(filterParam)
      : undefined;
  return next;
}

/** The shared search of a site, range and filters, for links. */
export const searchOf = (
  site: string,
  range: PickedRange,
  filters: readonly Filter[],
): AnalyticsSearch => ({
  site,
  ...(range !== "30d" && { range }),
  ...(filters.length > 0 && { f: filters.map(filterParam) }),
});

export type SiteVitals = Schemas["SiteVitals"];
export type VitalsRow = Schemas["VitalsRow"];
export type VitalStat = Schemas["VitalStat"];

/** What Web Vitals filter by: what they record. */
export const vitalDimensions = [
  "page",
  "hostname",
  "country",
  "browser",
  "browser_version",
  "os",
  "device",
  "service",
  "release",
] as const;

/** A site's Web Vitals with one metric over time and its breakdowns. */
export const siteVitalsQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
  metric: Vital,
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "vitals",
      project,
      site,
      range,
      filters.map(filterParam),
      metric,
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/vitals", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              dimension: ["page", "device", "browser", "country"],
              metric,
              limit: 20,
            },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

export type SiteReplays = Schemas["SiteReplays"];
export type Replay = Schemas["Replay"];

/** What replays filter by. */
export const replayDimensions = [
  "page",
  "country",
  "browser",
  "os",
  "device",
  "release",
] as const;

/** A site's replays that began in a range, newest first. */
export const siteReplaysQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
  errorsOnly: boolean,
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "replays",
      project,
      site,
      range,
      filters.map(filterParam),
      errorsOnly,
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/replays", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              errors: errorsOnly,
              limit: 200,
            },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

export type SiteSession = Schemas["SiteSession"];
export type SessionEvent = Schemas["SessionEvent"];
export type Journey = Schemas["Journey"];

/**
 * A site's sessions for a range and filters, newest first, with every
 * flag in only; each page older than the one before.
 */
export const siteSessionsQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
  only: readonly SessionFlag[],
) =>
  infiniteQueryOptions({
    queryKey: [
      "analytics",
      "sessions",
      project,
      site,
      range,
      filters.map(filterParam),
      only,
    ],
    queryFn: ({ pageParam }) =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/sessions", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              only: [...only],
              before: pageParam || undefined,
              limit: 50,
            },
          },
        }),
      ),
    initialPageParam: "",
    getNextPageParam: (last) => last.next || undefined,
    // At most 500 sessions in the list: older pages drop the newest ones,
    // which Newest sessions reads again.
    maxPages: 10,
    placeholderData: keepPreviousData,
  });

/** One session's events, oldest first. */
export const siteSessionQuery = (
  project: string,
  site: string,
  session: string,
) =>
  queryOptions({
    queryKey: ["analytics", "session", project, site, session],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/sessions/{session}", {
          params: { path: { project, site, session } },
        }),
      ),
    // A live session gains events, and none of them reach the page as
    // they come: opening it again after half a minute reads it again.
    staleTime: 30_000,
  });

/** The paths a site's sessions took, steps page views long. */
export const siteJourneysQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
  steps: number,
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "journeys",
      project,
      site,
      range,
      filters.map(filterParam),
      steps,
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/journeys", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              steps,
              limit: 100,
            },
          },
        }),
      ),
    // Another step count's paths would draw past the diagram's columns.
    placeholderData: (prev, q) => (q?.queryKey[6] === steps ? prev : undefined),
  });

export type SitePage = Schemas["SitePage"];
export type SiteEvent = Schemas["SiteEvent"];

/** A site's pages for a range and filters, the most visited first. */
export const sitePagesQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "pages",
      project,
      site,
      range,
      filters.map(filterParam),
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/pages", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              limit: 100,
            },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

/** A site's custom events for a range and filters, the most frequent first. */
export const siteEventsQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "events",
      project,
      site,
      range,
      filters.map(filterParam),
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/events", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              limit: 200,
            },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

/** One custom event's property values for a range and filters. */
export const siteEventPropsQuery = (
  project: string,
  site: string,
  event: string,
  range: StatsRange,
  filters: readonly Filter[],
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "event-props",
      project,
      site,
      event,
      range,
      filters.map(filterParam),
    ],
    queryFn: () =>
      body(
        api.GET(
          "/api/v1/projects/{project}/sites/{site}/events/{event}/props",
          {
            params: {
              path: { project, site, event },
              query: {
                ...rangeQuery(range),
                filter: filters.map(filterParam),
                limit: 200,
              },
            },
          },
        ),
      ),
  });

export type SiteUser = Schemas["SiteUser"];
export type SiteCohort = Schemas["SiteCohort"];

/** The people a site saw in a range, the most sessions first. */
export const siteUsersQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "users",
      project,
      site,
      range,
      filters.map(filterParam),
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/users", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              limit: 100,
            },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

/** The days one person was seen on in a range. */
export const siteUserQuery = (
  project: string,
  site: string,
  user: string,
  range: StatsRange,
) =>
  queryOptions({
    queryKey: ["analytics", "user", project, site, user, range],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/users/{user}", {
          params: { path: { project, site, user }, query: rangeQuery(range) },
        }),
      ),
  });

/** A site's cohorts by day or week (the API picks when not given). */
export const siteRetentionQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
  bucket?: "day" | "week",
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "retention",
      project,
      site,
      range,
      filters.map(filterParam),
      bucket,
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/retention", {
          params: {
            path: { project, site },
            query: {
              ...rangeQuery(range),
              filter: filters.map(filterParam),
              bucket,
            },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

export type SiteGoals = Schemas["SiteGoals"];
export type Goal = Schemas["Goal"];
export type GoalStep = Schemas["GoalStep"];
export type Funnel = Schemas["Funnel"];
export type SiteFunnel = Schemas["SiteFunnel"];

/** A site's goals with their conversions for a range and filters. */
export const siteGoalsQuery = (
  project: string,
  site: string,
  range: StatsRange,
  filters: readonly Filter[],
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "goals",
      project,
      site,
      range,
      filters.map(filterParam),
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/goals", {
          params: {
            path: { project, site },
            query: { ...rangeQuery(range), filter: filters.map(filterParam) },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

export type PublicAddress = Schemas["PublicAddress"];

/** Where a site's public dashboard is and whether each address works,
 * checked by the server when asked. */
export const sitePublicQuery = (project: string, site: string) =>
  queryOptions({
    queryKey: ["analytics", "public", project, site],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/public", {
          params: { path: { project, site } },
        }),
      ),
    staleTime: 0,
  });

/** A site's funnels. */
export const siteFunnelsQuery = (project: string, site: string) =>
  queryOptions({
    queryKey: ["analytics", "funnels", project, site],
    queryFn: () =>
      list(
        api.GET("/api/v1/projects/{project}/sites/{site}/funnels", {
          params: { path: { project, site } },
        }),
      ),
  });

/** One funnel over a range and filters. */
export const siteFunnelQuery = (
  project: string,
  site: string,
  funnel: string,
  range: StatsRange,
  filters: readonly Filter[],
) =>
  queryOptions({
    queryKey: [
      "analytics",
      "funnel",
      project,
      site,
      funnel,
      range,
      filters.map(filterParam),
    ],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/funnels/{funnel}", {
          params: {
            path: { project, site, funnel },
            query: { ...rangeQuery(range), filter: filters.map(filterParam) },
          },
        }),
      ),
    placeholderData: keepPreviousData,
  });

export const useAddGoal = () =>
  useAnalyticsAction(
    ({
      project,
      site,
      goal,
    }: {
      project: string;
      site: string;
      goal: Schemas["CreateGoalRequest"];
    }) =>
      body(
        api.POST("/api/v1/projects/{project}/sites/{site}/goals", {
          params: { path: { project, site } },
          body: goal,
        }),
      ),
  );

export const useRemoveGoal = () =>
  useAnalyticsAction(
    ({
      project,
      site,
      goal,
    }: {
      project: string;
      site: string;
      goal: string;
    }) =>
      done(
        api.DELETE("/api/v1/projects/{project}/sites/{site}/goals/{goal}", {
          params: { path: { project, site, goal } },
        }),
      ),
  );

export const useAddFunnel = () =>
  useAnalyticsAction(
    ({
      project,
      site,
      funnel,
    }: {
      project: string;
      site: string;
      funnel: Schemas["CreateFunnelRequest"];
    }) =>
      body(
        api.POST("/api/v1/projects/{project}/sites/{site}/funnels", {
          params: { path: { project, site } },
          body: funnel,
        }),
      ),
  );

export const useRemoveFunnel = () =>
  useAnalyticsAction(
    ({
      project,
      site,
      funnel,
    }: {
      project: string;
      site: string;
      funnel: string;
    }) =>
      done(
        api.DELETE("/api/v1/projects/{project}/sites/{site}/funnels/{funnel}", {
          params: { path: { project, site, funnel } },
        }),
      ),
  );

export type SiteTracking = Schemas["SiteTracking"];

/** Whether a site's tracking script works (two store reads, no fetch). */
export const siteTrackingQuery = (project: string, site: string) =>
  queryOptions({
    queryKey: ["analytics", "tracking", project, site],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/tracking", {
          params: { path: { project, site } },
        }),
      ),
    staleTime: 60_000,
  });

/**
 * Checks a site's pages now (`dock analytics check`); the answer replaces
 * the tracking state.
 */
export function useCheckSite(project: string, site: string) {
  const client = useQueryClient();
  return useAction(
    async () => {
      const tracking = await body(
        api.POST("/api/v1/projects/{project}/sites/{site}/check", {
          params: { path: { project, site } },
        }),
      );
      client.setQueryData(siteTrackingQuery(project, site).queryKey, tracking);
      return tracking;
    },
    () => [],
  );
}

export type SiteBots = Schemas["SiteBots"];

/** What bots did on a site in a range (ADR 0116); filters don't apply. */
export const siteBotsQuery = (
  project: string,
  site: string,
  range: StatsRange,
) =>
  queryOptions({
    queryKey: ["analytics", "bots", project, site, range],
    queryFn: () =>
      body(
        api.GET("/api/v1/projects/{project}/sites/{site}/bots", {
          params: { path: { project, site }, query: rangeQuery(range) },
        }),
      ),
    placeholderData: keepPreviousData,
  });
