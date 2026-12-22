import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, Link } from "@tanstack/react-router";
import { useMemo } from "react";
import {
  queries,
  servicePath,
  useReleaseHistory,
  useService,
} from "../data/queries";
import type { Service, ServiceRef } from "../data/types";
import { AppMetricsPanel } from "../features/appmetrics/AppMetricsPanel";
import { appMetricsQuery } from "../features/appmetrics/data";
import {
  type MonitorRange,
  pickedSpan,
  plans,
  rangeOf,
  rangeText,
  shownRange,
} from "../features/monitor/range";
import type { Span } from "../features/monitor/signals";
import { releaseMarkers } from "../features/service/releaseMarkers";
import { LineChart } from "../features/stats/LineChart";
import { useLiveService } from "../features/stats/live";
import { LiveNote, Stat } from "../features/stats/parts";
import type { Point } from "../features/stats/series";
import { uptimeChecks } from "../features/uptime/data";
import { UptimeResults } from "../features/uptime/UptimePanel";
import { useOrg } from "../shell/location";
import { cpus, pct, size } from "../ui/format";
import { SectionHead } from "../ui/kit";

const MiB = 1024 * 1024;

// Monitor's Resources view (ADR 0076): CPU and memory, live while open,
// and over the range or the stretch picked on the charts; its app
// metrics' pinned charts (ADR 0075); then, where it has a domain or
// checks, how its uptime checks do (ADR 0055). The checks and the health
// check are set up in Settings › Health and uptime (ADR 0099).
// /shop/production/web/monitor/resources?range=24h, #uptime for the checks.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/monitor/resources",
)({
  loaderDeps: ({ search }) => ({ range: rangeOf(search) }),
  loader: ({ context: { queryClient }, params, deps }) => {
    void queryClient.prefetchQuery(
      appMetricsQuery(servicePath(params), appRange(deps.range)),
    );
    return Promise.all([
      queryClient.ensureQueryData(
        queries.serviceStats(servicePath(params), plans[deps.range].stats),
      ),
      queryClient.ensureQueryData(uptimeChecks(servicePath(params))),
      queryClient.ensureQueryData(queries.releases(servicePath(params))),
    ]);
  },
  component: Resources,
});

/** App metrics start at a day: the shortest range that covers 3 hours. */
const appRange = (range: MonitorRange) => (range === "3h" ? "24h" : range);

function Resources() {
  const ref = servicePath(Route.useParams());
  const search = Route.useSearch();
  const view = useService(ref);
  const range = shownRange(rangeOf(search), view.domains.length > 0);
  const { service } = view;
  const live = useLiveService(ref);
  const checked = view.domains.length > 0 || !!view.uptime;

  return (
    <>
      <section aria-label="Now" className="flex flex-col gap-2">
        <Now service={service} />
        {service.usage ||
        (service.status.state === "running" && live !== "live") ? (
          <LiveNote state={live} />
        ) : (
          <span className="text-xs text-mut">
            {service.status.state === "running"
              ? "Waiting for the first sample."
              : "No running container, so no live numbers."}
          </span>
        )}
      </section>
      <section aria-labelledby="history">
        <SectionHead id="history">CPU and memory</SectionHead>
        <History
          serviceRef={ref}
          range={range}
          picked={pickedSpan(search)}
          service={service}
        />
      </section>
      <AppMetricsPanel
        serviceRef={ref}
        range={appRange(range)}
        shows={
          pickedSpan(search) || appRange(range) !== range
            ? rangeText[appRange(range)].toLowerCase()
            : undefined
        }
      />
      {checked && <Uptime serviceRef={ref} />}
    </>
  );
}

function Uptime({ serviceRef: ref }: { serviceRef: ServiceRef }) {
  const org = useOrg();
  const checks = useSuspenseQuery(uptimeChecks(ref)).data;
  return (
    <section id="uptime" aria-labelledby="uptime-head">
      <SectionHead
        id="uptime-head"
        right={
          <Link
            to="/$org/$project/$environment/$service/settings"
            params={{ org, ...ref }}
            hash="health"
            className="btn sm"
          >
            {checks.length > 0 ? "Set up checks" : "Add a check"}
          </Link>
        }
      >
        Uptime
      </SectionHead>
      {checks.length > 0 ? (
        <UptimeResults checks={checks} />
      ) : (
        <p className="text-mut">Nothing checks its domains from outside yet.</p>
      )}
    </section>
  );
}

function Now({ service: s }: { service: Service }) {
  const u = s.usage;
  const none = <span className="text-faint">-</span>;
  return (
    <div className="flex flex-wrap gap-x-10 gap-y-3">
      <Stat
        label="CPU"
        value={
          u
            ? pct(
                s.effective_cpus
                  ? u.cpu_percent / s.effective_cpus
                  : u.cpu_percent,
              )
            : none
        }
        of={
          s.effective_cpus
            ? `of ${cpus(s.effective_cpus)}${s.cpus_from_default ? " default" : ""}`
            : "of a core"
        }
      />
      <Stat
        label="Memory"
        value={u ? size(u.memory_bytes) : none}
        of={
          s.effective_memory_mb
            ? `/ ${size(s.effective_memory_mb * MiB)}${s.memory_from_default ? " default" : ""}`
            : undefined
        }
      />
      <Stat
        label="Disk read"
        value={u ? `${size(u.io_read_bytes_per_sec)}/s` : none}
      />
      <Stat
        label="Disk write"
        value={u ? `${size(u.io_write_bytes_per_sec)}/s` : none}
      />
    </div>
  );
}

function History({
  serviceRef: ref,
  range,
  picked,
  service: s,
}: {
  serviceRef: ServiceRef;
  range: MonitorRange;
  picked: Span | undefined;
  service: Service;
}) {
  const { data: stats, dataUpdatedAt } = useSuspenseQuery(
    queries.serviceStats(ref, plans[range].stats),
  );
  const releases = useReleaseHistory(ref);
  const from = picked?.[0] ?? dataUpdatedAt - plans[range].ms;
  const to = picked?.[1] ?? dataUpdatedAt;
  const markers = useMemo(
    () => releaseMarkers(releases, from).filter((m) => m.t < to),
    [releases, from, to],
  );
  const share = s.effective_cpus || 1;
  const series = useMemo(() => {
    const of = (pick: (p: (typeof stats.points)[number]) => number): Point[] =>
      stats.points.flatMap((p) => {
        const t = Date.parse(p.time);
        return t >= from && t < to ? [{ t, v: pick(p) }] : [];
      });
    return {
      cpu: of((p) => p.cpu_percent / share),
      memory: of((p) => p.memory_bytes),
    };
  }, [stats, share, from, to]);
  if (stats.points.length === 0)
    return (
      <p className="text-mut">
        No history yet: a point is recorded every minute while it runs.
      </p>
    );
  const common = {
    from,
    to,
    ended: !!picked,
    markers,
    resolution: stats.resolution_seconds,
  };
  const memoryLimit = s.effective_memory_mb * MiB;
  return (
    <div className="mt-2 grid gap-x-8 gap-y-5 lg:grid-cols-2">
      <LineChart
        {...common}
        title={
          s.effective_cpus
            ? `CPU, share of ${cpus(s.effective_cpus)}`
            : "CPU, share of a core"
        }
        points={series.cpu}
        max={100}
        maxNote={s.effective_cpus ? "limit" : undefined}
        format={pct}
      />
      <LineChart
        {...common}
        title="Memory"
        points={series.memory}
        max={memoryLimit || Math.max(1, ...series.memory.map((p) => p.v)) * 1.2}
        maxNote={memoryLimit ? "limit" : undefined}
        format={size}
      />
    </div>
  );
}
