import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { useMemo } from "react";
import { queries, servicePath, useService } from "../data/queries";
import type { ServiceRef, ServiceTraffic } from "../data/types";
import { RequestsTools } from "../features/service/RequestsTools";
import { RangeSwitch, Stat } from "../features/stats/parts";
import { BarChart } from "../features/traffic/BarChart";
import {
  barLabel,
  barMs,
  toBars,
  trafficRange,
  trafficRangeLabel,
  trafficRangeMs,
  trafficRanges,
  validateTrafficRange,
} from "../features/traffic/series";
import { useOrg } from "../shell/location";
import { bytes, size } from "../ui/format";
import { Panel, SectionHead } from "../ui/kit";

// What a service's domains served (ADR 0033): totals, requests over time
// and the most requested endpoints. Visitors are Dock Analytics' (the
// Analytics tab, ADR 0040).
// /shop/production/web/traffic?range=7d
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/requests/",
)({
  validateSearch: validateTrafficRange,
  loaderDeps: ({ search }) => ({
    range: search.range ?? trafficRange.get(),
  }),
  loader: ({ context: { queryClient }, params, deps }) =>
    queryClient.ensureQueryData(
      queries.serviceTraffic(servicePath(params), deps.range),
    ),
  component: TrafficTab,
});

const count = (n: number) => n.toLocaleString("en-US");

function TrafficTab() {
  const org = useOrg();
  const ref = servicePath(Route.useParams());
  const range = Route.useSearch().range ?? trafficRange.get();
  const navigate = Route.useNavigate();
  const { domains } = useService(ref);
  const { data: traffic, dataUpdatedAt } = useSuspenseQuery(
    queries.serviceTraffic(ref, range),
  );
  const hosts = domains.filter((d) => !d.redirect_to).map((d) => d.hostname);

  if (!hosts.length && !traffic.totals.requests) {
    return (
      <p className="text-mut">
        Requests are counted on a service's domains, and it has none yet.{" "}
        <Link
          to="/$org/$project/$environment/$service/settings"
          params={{ org, ...ref }}
          hash="domains"
          className="btn sm ml-1"
        >
          Add a domain
        </Link>
      </p>
    );
  }
  return (
    <>
      <RequestsTools>
        <RangeSwitch
          value={range}
          options={trafficRanges}
          onChange={(r) => {
            trafficRange.set(r);
            navigate({
              search: { range: r },
              replace: true,
            });
          }}
        />
      </RequestsTools>
      {traffic.totals.requests === 0 ? (
        <p className="text-mut">
          No requests in the {trafficRangeLabel[range].toLowerCase()}. New ones
          show within a minute.
        </p>
      ) : (
        <section
          aria-label={trafficRangeLabel[range]}
          className="flex flex-col gap-5"
        >
          <Totals traffic={traffic} />
          <Chart traffic={traffic} to={dataUpdatedAt} />
        </section>
      )}
      {traffic.paths.length > 0 && (
        <section aria-labelledby="endpoints">
          <SectionHead id="endpoints">Most requested</SectionHead>
          <Endpoints traffic={traffic} serviceRef={ref} />
        </section>
      )}
    </>
  );
}

function Totals({ traffic: { totals: t } }: { traffic: ServiceTraffic }) {
  return (
    <div className="flex flex-wrap gap-x-10 gap-y-3 tabular-nums">
      <Stat label="Requests" value={count(t.requests)} />
      <Stat
        label="Errors"
        value={
          <>
            <span className={t.status_4xx ? "text-warn" : undefined}>
              {count(t.status_4xx)}
            </span>
            <span className="text-sm font-normal text-mut"> 4xx · </span>
            <span className={t.status_5xx ? "text-fail" : undefined}>
              {count(t.status_5xx)}
            </span>
            <span className="text-sm font-normal text-mut"> 5xx</span>
          </>
        }
      />
      <Stat label="Avg time" value={Math.round(t.avg_duration_ms)} of="ms" />
      <Stat
        label="Sent"
        value={t.bytes < 1 << 20 ? size(t.bytes) : bytes(t.bytes)}
      />
    </div>
  );
}

function Chart({ traffic, to }: { traffic: ServiceTraffic; to: number }) {
  const range = traffic.range;
  const from = to - trafficRangeMs[range];
  const bars = useMemo(
    () => toBars(traffic.points, barMs[range]),
    [traffic.points, range],
  );
  return (
    <BarChart
      title="Requests"
      per={barLabel[range]}
      bars={bars}
      from={from - (from % barMs[range])}
      to={to}
      bucketMs={barMs[range]}
    />
  );
}

/**
 * The most requested endpoints: their share, 5xx count and p95 (from
 * Caddy's access log; 0 is unknown, rows before the timings were kept).
 * A row opens the endpoint's traces (ADR 0075).
 */
function Endpoints({
  traffic,
  serviceRef: ref,
}: {
  traffic: ServiceTraffic;
  serviceRef: ServiceRef;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const { paths, totals } = traffic;
  const most = paths[0]?.requests || 1;
  const share = (n: number) =>
    n * 100 < totals.requests
      ? "<1%"
      : `${Math.round((n * 100) / Math.max(1, totals.requests))}%`;
  const to = "/$org/$project/$environment/$service/requests/traces";
  return (
    <Panel>
      <table className="tabular-nums">
        <thead>
          <tr>
            <th className="max-sm:hidden">Method</th>
            <th>Path</th>
            <th className="text-right">Requests</th>
            <th className="text-right max-sm:hidden">Share</th>
            <th className="max-lg:hidden" />
            <th className="text-right">5xx</th>
            <th className="text-right">p95</th>
            <th>
              <span className="sr-only">Traces</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {paths.map((p) => {
            const link = {
              to,
              params: { org, ...ref },
              search: { route: p.path },
            } as const;
            return (
              <tr
                key={`${p.method} ${p.path}`}
                className="cursor-pointer hover:bg-hover"
                onClick={() => navigate(link)}
              >
                <td className="font-mono text-mut max-sm:hidden">{p.method}</td>
                <td className="w-full max-w-0 min-w-[120px] truncate font-mono max-sm:break-all max-sm:whitespace-normal">
                  <span className="block text-xs text-mut sm:hidden">
                    {p.method}
                  </span>
                  <Link
                    {...link}
                    title={`Traces of ${p.path}`}
                    className="no-underline"
                    onClick={(e) => e.stopPropagation()}
                  >
                    {p.path}
                  </Link>
                </td>
                <td className="text-right">{count(p.requests)}</td>
                <td className="text-right text-mut max-sm:hidden">
                  {share(p.requests)}
                </td>
                <td className="w-[164px] min-w-[164px] align-middle max-lg:hidden">
                  <div
                    className="h-1.5 rounded-xs bg-info/55"
                    style={{ width: `${(p.requests / most) * 140}px` }}
                  />
                </td>
                <td
                  className={`text-right ${p.errors ? "text-fail" : "text-faint"}`}
                >
                  {count(p.errors)}
                </td>
                <td className="text-right">
                  {p.p95_ms ? (
                    `${Math.round(p.p95_ms)} ms`
                  ) : (
                    <span className="text-faint" title="Not measured yet">
                      ·
                    </span>
                  )}
                </td>
                <td aria-hidden className="w-px text-right text-faint">
                  ›
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </Panel>
  );
}
