import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { clock } from "../../ui/format";
import { LineChart } from "../stats/LineChart";
import { niceMax } from "../traffic/series";
import { BreakdownTable } from "./BreakdownTable";
import {
  type AnalyticsRow,
  type CompareTo,
  type Filter,
  type Site,
  type SiteStats,
  type StatsRange,
  siteStatsQuery,
  useBreakdown,
  useSiteLive,
} from "./data";
import { GoalsPanel } from "./GoalsPanel";
import {
  charted,
  chartMarkers,
  count,
  country,
  delta,
  duration,
  Kpi,
  points,
} from "./parts";
import { ReleasesTable } from "./Releases";
import { length } from "./ranges";

// A site's dashboard (ADR 0037, mock C): the numbers against the period
// before, the chart with deploys and domain moves beside who is there
// now, then the breakdowns. Clicking a value filters by it. The globe is a view of its
// own (GlobeView).

export function Dashboard({
  project,
  site,
  range,
  cmp,
  filters,
  onPick,
}: {
  project: string;
  site: Site;
  range: StatsRange;
  /** What the numbers are compared with, unless the range before. */
  cmp?: CompareTo;
  filters: Filter[];
  /** A value was clicked: filter by it (row carries its label). */
  onPick: (dimension: string, row: AnalyticsRow) => void;
}) {
  const {
    data: stats,
    error,
    refetch,
  } = useQuery(siteStatsQuery(project, site.name, range, filters, cmp));
  return (
    <div className="flex flex-col gap-6">
      {error && <ErrorBlock error={error} onRetry={() => refetch()} />}
      {stats && !stats.store_online && (
        <p className="text-warn-text">{stats.store_error}</p>
      )}
      {stats?.notice && <p className="text-mut">{stats.notice}</p>}
      <div className="grid gap-x-8 gap-y-6 lg:grid-cols-[minmax(0,1fr)_260px]">
        <div className="flex min-w-0 flex-col gap-6">
          {stats ? (
            <Numbers stats={stats} range={range} cmp={cmp} />
          ) : (
            !error && <p className="text-mut">Loading…</p>
          )}
        </div>
        <Live project={project} site={site.name} />
      </div>
      {stats && (
        <Breakdowns
          project={project}
          info={site}
          site={site.name}
          stats={stats}
          range={range}
          filters={filters}
          onPick={onPick}
        />
      )}
      <p className="text-xs text-faint">
        Locations:{" "}
        <a href="https://db-ip.com" target="_blank" rel="noreferrer">
          IP Geolocation by DB-IP
        </a>{" "}
        (CC BY 4.0). Cookieless: a visitor is counted once per day.
      </p>
    </div>
  );
}

type Metric = "visitors" | "pageviews";

function Numbers({
  stats,
  range,
  cmp,
}: {
  stats: SiteStats;
  range: StatsRange;
  cmp?: CompareTo;
}) {
  const [metric, setMetric] = useState<Metric>("visitors");
  const o = stats.overview;
  const p = stats.previous;
  const against =
    cmp === "year" ? "a year before" : `previous ${length(range)}`;
  const changes = {
    visitors: delta(o.visitors, p.visitors, against),
    pageviews: delta(o.pageviews, p.pageviews, against),
    sessions: delta(o.sessions, p.sessions, against),
    bounce:
      o.sessions && p.sessions
        ? points(o.bounce_rate, p.bounce_rate, against)
        : undefined,
    duration: delta(o.duration_ms, p.duration_ms, against, duration),
    events: delta(o.events, p.events, against),
  };
  return (
    <>
      <div className="grid grid-cols-3 gap-x-4 gap-y-3 tabular-nums sm:grid-cols-6">
        <Kpi
          label="Visitors"
          value={count(o.visitors)}
          change={changes.visitors}
          note={
            stats.missed
              ? {
                  text: `+ about ${count(stats.missed)} the script missed`,
                  title:
                    "Pages browsers loaded that the analytics script didn't report, from Dock's proxy: blocked, or closed before it ran",
                }
              : undefined
          }
          on={metric === "visitors"}
          onClick={() => setMetric("visitors")}
        />
        <Kpi
          label="Page views"
          value={count(o.pageviews)}
          change={changes.pageviews}
          on={metric === "pageviews"}
          onClick={() => setMetric("pageviews")}
        />
        <Kpi
          label="Sessions"
          value={count(o.sessions)}
          change={changes.sessions}
        />
        <Kpi
          label="Bounce rate"
          value={`${Math.round(o.bounce_rate * 100)}%`}
          change={changes.bounce}
        />
        <Kpi
          label="Session length"
          value={duration(o.duration_ms)}
          change={changes.duration}
        />
        <Kpi label="Events" value={count(o.events)} change={changes.events} />
      </div>
      <Chart stats={stats} metric={metric} ended={/\.\.\d/.test(range)} />
    </>
  );
}

/**
 * Two columns that each stack tight, so a short panel leaves no hole; on
 * a phone the first column's (pages, sources, events) come first.
 */
function Breakdowns({
  project,
  info,
  site,
  stats,
  range,
  filters,
  onPick,
}: {
  project: string;
  info: Site;
  site: string;
  stats: SiteStats;
  range: StatsRange;
  filters: Filter[];
  onPick: (dimension: string, row: AnalyticsRow) => void;
}) {
  const panel = { project, site, stats, range, filters, onPick };
  return (
    <>
      <div className="grid items-start gap-x-8 gap-y-6 lg:grid-cols-2">
        <div className="flex min-w-0 flex-col gap-6">
          <Breakdown
            {...panel}
            title="Pages"
            tabs={[
              ["Top", "page"],
              ["Entry", "entry_page"],
              ["Exit", "exit_page"],
            ]}
          />
          <Breakdown
            {...panel}
            title="Sources"
            tabs={[
              ["Referrers", "referrer"],
              ["Channels", "channel"],
              ["Campaigns", "utm_campaign"],
            ]}
          />
          <Breakdown
            {...panel}
            title="Events"
            tabs={[
              ["Custom", "event"],
              ["Outbound links", "outbound"],
            ]}
          />
        </div>
        <div className="flex min-w-0 flex-col gap-6">
          <Breakdown
            {...panel}
            title="Domains"
            tabs={[
              ["Domains", "hostname"],
              ["Releases", "release"],
              ["Services", "service"],
            ]}
          />
          <GoalsPanel
            project={project}
            site={site}
            range={range}
            filters={filters}
          />
          <Breakdown
            {...panel}
            title="Locations"
            tabs={[
              ["Countries", "country"],
              ["Regions", "region"],
              ["Cities", "city"],
            ]}
          />
          <Breakdown
            {...panel}
            title="Devices"
            tabs={[
              ["Browsers", "browser"],
              ["OS", "os"],
              ["Devices", "device"],
            ]}
          />
        </div>
      </div>
      <ReleasesTable project={project} site={info} />
    </>
  );
}

function Chart({
  stats,
  metric,
  ended,
}: {
  stats: SiteStats;
  metric: Metric;
  ended: boolean;
}) {
  const step = stats.bucket === "hour" ? 3_600_000 : 86_400_000;
  const start = stats.from - (stats.from % step);
  const points = useMemo(() => {
    const series = stats.series ?? [];
    if (!series.length) return [];
    const at = new Map(series.map((p) => [p.t, p[metric]]));
    const out = [];
    for (let t = start; t < stats.to; t += step) {
      out.push({ t, v: at.get(t) ?? 0 });
    }
    return out;
  }, [stats, metric, step, start]);
  const markers = useMemo(() => chartMarkers(stats.markers), [stats.markers]);
  const bands = useMemo(
    () =>
      (stats.outages ?? []).map((o) => {
        const from = Date.parse(o.from);
        const to = o.to ? Date.parse(o.to) : stats.to;
        return {
          from,
          to,
          label: o.to
            ? `down ${Math.max(1, Math.round((to - from) / 60_000))} min`
            : `down since ${clock(o.from)}`,
        };
      }),
    [stats.outages, stats.to],
  );
  return (
    <LineChart
      title={`${metric === "visitors" ? "Visitors" : "Page views"} per ${stats.bucket}`}
      points={points}
      from={start}
      to={stats.to}
      ended={ended}
      resolution={step / 1000}
      max={niceMax(Math.max(4, ...points.map((p) => p.v)))}
      format={charted}
      markers={markers}
      bands={bands}
      empty="Nothing counted in this range."
      roomy
    />
  );
}

function Breakdown({
  title,
  tabs,
  project,
  site,
  stats,
  range,
  filters,
  onPick,
}: {
  title: string;
  tabs: [label: string, dimension: string][];
  project: string;
  site: string;
  stats: SiteStats;
  range: StatsRange;
  filters: Filter[];
  onPick: (dimension: string, row: AnalyticsRow) => void;
}) {
  const [tab, setTab] = useState(0);
  const [label, dimension] = tabs[tab] ?? ["Top", "page"];
  const loaded = stats.breakdowns[dimension];
  const fetched = useBreakdown(
    project,
    site,
    range,
    filters,
    dimension,
    !loaded && stats.store_online,
  );
  return (
    <section aria-label={title} className="flex min-w-0 flex-col gap-1.5">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <h3 className="text-sm font-semibold">{title}</h3>
        {tabs.length > 1 && (
          <span className="seg">
            {tabs.map(([l], i) => (
              <button
                key={l}
                type="button"
                aria-pressed={i === tab}
                onClick={() => setTab(i)}
              >
                {l}
              </button>
            ))}
          </span>
        )}
      </div>
      <BreakdownTable
        dimension={dimension}
        label={label}
        rows={loaded ?? fetched.data}
        error={fetched.error}
        onPick={onPick}
      />
    </section>
  );
}

const kindLabel = {
  pageview: "page",
  event: "event",
  outbound: "link",
} as const;

function Live({ project, site }: { project: string; site: string }) {
  const { live, lost, paused } = useSiteLive(project, site);
  return (
    <section aria-labelledby="live" className="flex flex-col gap-2">
      <h3 id="live" className="flex flex-wrap items-baseline gap-x-2">
        <span className="text-2xl leading-none font-semibold text-ok tabular-nums">
          {live ? count(live.visitors) : "–"}
        </span>
        <span className="text-sm">
          live {live?.visitors === 1 ? "visitor" : "visitors"}
        </span>
        <span className="text-xs text-faint">
          {lost ? (
            <span className="text-fail">{lost}</span>
          ) : paused ? (
            "paused while hidden"
          ) : (
            "last 5 min"
          )}
        </span>
      </h3>
      <ol className="flex flex-col text-xs lg:max-h-[260px] lg:overflow-y-auto">
        {live?.recent?.map((v, i) => (
          <li
            key={i}
            className="grid grid-cols-[52px_40px_minmax(0,1fr)] gap-x-2 border-b border-soft py-1"
          >
            <span className="text-faint tabular-nums">{clock(v.at)}</span>
            <span className="text-mut">{kindLabel[v.kind]}</span>
            <span className="truncate" title={v.name || v.path}>
              {v.kind === "pageview" ? v.path : v.name}
              {(v.city || v.country) && (
                <span className="text-faint">
                  {" "}
                  · {v.city || country(v.country ?? "")}
                </span>
              )}
            </span>
          </li>
        ))}
        {live && !live.recent?.length && (
          <li className="text-mut">Nothing in the last five minutes.</li>
        )}
      </ol>
    </section>
  );
}
