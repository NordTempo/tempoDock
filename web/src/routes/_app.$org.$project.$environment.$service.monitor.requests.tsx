import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { queries, servicePath, useService } from "../data/queries";
import type { ServiceRef, ServiceTraffic } from "../data/types";
import {
  pickedSpan,
  plans,
  rangeOf,
  rangeText,
  viewSpan,
} from "../features/monitor/range";
import {
  quantile,
  type Served,
  served,
  timed,
  touched,
} from "../features/monitor/signals";
import { msText, timeText } from "../features/monitor/useSignals";
import { Stat } from "../features/stats/parts";
import { useOrg } from "../shell/location";
import { bytes, size } from "../ui/format";
import { Panel, SectionHead } from "../ui/kit";

const hour = 3_600_000;

// Monitor's Requests view (ADR 0033): what the service's domains served
// over the range or the stretch picked on the charts, and the most
// requested endpoints, which are counted by the hour. Visitors are Dock
// Analytics' (ADR 0040).
// /shop/production/web/monitor/requests?range=7d
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/monitor/requests",
)({
  loaderDeps: ({ search: { range, from, to } }) => ({ range, from, to }),
  loader: async ({ context: { queryClient }, params, deps }) => {
    const ref = servicePath(params);
    const plan = plans[rangeOf(deps)];
    const hours = touched(viewSpan(deps), hour);
    await Promise.all([
      queryClient.ensureQueryData(queries.serviceTraffic(ref, plan.traffic)),
      queryClient.ensureQueryData(hoursQuery(ref, plan.traffic, hours)),
    ]);
    return { hours };
  },
  component: Requests,
});

const hoursQuery = (
  ref: ServiceRef,
  range: ServiceTraffic["range"],
  [from, to]: readonly [number, number],
) =>
  queries.trafficHours(
    ref,
    range,
    new Date(from).toISOString(),
    new Date(to).toISOString(),
  );

const count = (n: number) => n.toLocaleString("en-US");

function Requests() {
  const org = useOrg();
  const ref = servicePath(Route.useParams());
  const search = Route.useSearch();
  const { hours } = Route.useLoaderData();
  const range = rangeOf(search);
  const plan = plans[range];
  const { domains } = useService(ref);
  const { data: traffic, dataUpdatedAt: now } = useSuspenseQuery(
    queries.serviceTraffic(ref, plan.traffic),
  );
  const { data: part } = useSuspenseQuery(hoursQuery(ref, plan.traffic, hours));
  const picked = pickedSpan(search);
  const total = served(
    timed(traffic.points),
    plan.traffic === "24h" ? (picked ?? [now - plan.ms, now]) : hours,
  );

  if (!domains.some((d) => !d.redirect_to) && !total.requests)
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
  if (!total.requests)
    return (
      <p className="text-mut">
        {picked
          ? picked[0] < now - plans["30d"].ms
            ? "Requests are kept for 30 days."
            : "No requests in this time."
          : `No requests in the ${rangeText[range].toLowerCase()}. New ones show within a minute.`}
      </p>
    );
  return (
    <>
      <Totals total={total} bounds={traffic.latency_bounds_ms ?? []} />
      {part.paths.length > 0 && (
        <section aria-labelledby="endpoints">
          <SectionHead
            id="endpoints"
            aside={
              (picked || range === "3h") &&
              `by the hour, ${timeText(hours[0], hours)} to ${hours[1] > now ? "now" : timeText(hours[1], hours)}`
            }
          >
            Most requested
          </SectionHead>
          <Endpoints traffic={part} serviceRef={ref} />
        </section>
      )}
    </>
  );
}

function Totals({ total: t, bounds }: { total: Served; bounds: number[] }) {
  const p95 = quantile(t.latency, bounds, 0.95);
  return (
    <div className="flex flex-wrap gap-x-10 gap-y-3 tabular-nums">
      <Stat label="Requests" value={count(t.requests)} />
      <Stat
        label="Errors"
        value={
          <>
            <span className={t.client ? "text-warn" : undefined}>
              {count(t.client)}
            </span>
            <span className="text-sm font-normal text-mut"> 4xx · </span>
            <span className={t.server ? "text-fail" : undefined}>
              {count(t.server)}
            </span>
            <span className="text-sm font-normal text-mut"> 5xx</span>
          </>
        }
      />
      <Stat
        label="Response time"
        value={msText(p95 ?? t.ms / t.requests)}
        of={p95 === undefined ? "average" : "p95"}
      />
      <Stat
        label="Sent"
        value={t.bytes < 1 << 20 ? size(t.bytes) : bytes(t.bytes)}
      />
    </div>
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
  const to = "/$org/$project/$environment/$service/monitor/traces";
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
