import { useQuery } from "@tanstack/react-query";
import {
  createFileRoute,
  Link,
  Outlet,
  retainSearchParams,
  useMatches,
  useNavigate,
  useSearch,
} from "@tanstack/react-router";
import { queries, servicePath, useService } from "../data/queries";
import { errorsQuery } from "../features/errors/data";
import { seenIn } from "../features/errors/parts";
import {
  monitorRange,
  monitorRanges,
  monitorSearch,
  pickedSpan,
  plans,
  rangeOf,
  rangeText,
  shownRange,
} from "../features/monitor/range";
import { SignalLanes } from "../features/monitor/SignalLanes";
import type { Span } from "../features/monitor/signals";
import { useOutgoing } from "../features/monitor/useOutgoing";
import { timeText, useSignals } from "../features/monitor/useSignals";
import { viewsFor } from "../features/monitor/views";
import { ErrorCount, Warning } from "../features/service/Marks";
import { useTabMarks } from "../features/service/tabMarks";
import { RangeSwitch } from "../features/stats/parts";
import { useOrg } from "../shell/location";
import { ErrorBlock } from "../ui/ErrorBlock";
import { useResizeObserver } from "../ui/hooks";
import { Page } from "../ui/kit";
import { TabStrip } from "../ui/TabStrip";

// A service's Monitor tab: its signals on one time axis with a line where
// each release went live, and under them what explains a bump: Logs (the
// index), Requests, Outgoing (with charts of its own once Dock sees what the
// service calls), Traces, Errors or Resources, each its own route. The range
// and the stretch picked on the charts are in the address
// (?range=24h&from=…&to=…), hold for every view, and stay from one service
// to the next.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/monitor",
)({
  validateSearch: monitorSearch,
  search: { middlewares: [retainSearchParams(["range", "from", "to"])] },
  loader: ({ context: { queryClient }, params }) => {
    const plan = plans[monitorRange.get()];
    void queryClient.prefetchQuery(
      queries.serviceStats(servicePath(params), plan.stats),
    );
    return queryClient.prefetchQuery(
      queries.releases(servicePath(params), 100),
    );
  },
  component: Monitor,
});

function Monitor() {
  const org = useOrg();
  const ref = servicePath(Route.useParams());
  const search = Route.useSearch();
  const navigate = useNavigate();
  const view = useService(ref);
  const at = useMatches({ select: (ms) => ms.at(-1)?.routeId });
  const web = view.domains.length > 0;
  const asked = useSearch({ strict: false }).host;
  const out = useOutgoing(
    ref,
    { ...search, host: asked },
    !!at?.endsWith("/monitor/outgoing"),
  );
  const outgoing = out.seen;
  const host = outgoing ? asked : undefined;
  const range = shownRange(rangeOf(search), web || outgoing);
  const picked = pickedSpan(search);
  const usual = useSignals(ref, range, !outgoing, "time");
  const { signals, error, retry } = outgoing ? out : usual;
  const issues = useQuery({ ...errorsQuery(ref), enabled: web }).data?.issues;
  const { uptime } = useTabMarks(ref, view);
  const logs = at === "/_app/$org/$project/$environment/$service/monitor/";
  const resources = at?.endsWith("/monitor/resources");
  const bar = useResizeObserver<HTMLDivElement>((el) =>
    document.documentElement.style.setProperty(
      "--monitor-height",
      `${el.offsetHeight}px`,
    ),
  );
  const measured =
    outgoing ||
    !signals ||
    signals.signals.some((s) => s.values.some((v) => v !== undefined));
  const lanes = measured && !(resources && !web);
  const height = (outgoing ? (web && !host ? 4 : 3) : web ? 4 : 2) * 42 + 43;
  const pick = (span: Span | undefined) =>
    navigate({
      to: ".",
      search: (s) => ({
        ...s,
        range,
        from: span && Math.floor(span[0]),
        to: span && Math.ceil(span[1]),
      }),
      resetScroll: false,
    });
  return (
    <>
      <div
        ref={bar}
        className={`z-[5] flex-none bg-page ${logs ? "monitor-stuck" : ""}`}
      >
        <div className="mx-auto w-full max-w-page px-4 pt-2 sm:px-7">
          {measured && (
            <div className="flex min-h-8 flex-wrap items-center gap-x-3">
              {host && (
                <>
                  <h2 className="min-w-0 truncate font-mono font-semibold">
                    {host}
                  </h2>
                  <Link
                    to="/$org/$project/$environment/$service/monitor/outgoing"
                    params={{ org, ...ref }}
                    className="btn sm"
                  >
                    All hosts
                  </Link>
                </>
              )}
              {(picked || !host) && (
                <h2 className="font-semibold">
                  {picked
                    ? `${timeText(picked[0], signals?.span ?? picked)} to ${timeText(picked[1], signals?.span ?? picked)}`
                    : rangeText[range]}
                </h2>
              )}
              {picked ? (
                <button
                  type="button"
                  className="btn sm"
                  onClick={() => pick(undefined)}
                >
                  Show all {range}
                </button>
              ) : (
                lanes &&
                !host && (
                  <span className="text-xs text-mut max-md:hidden">
                    Drag over the charts to pick a time
                  </span>
                )
              )}
              <span className="ml-auto text-xs">
                <RangeSwitch
                  value={range}
                  options={
                    web || outgoing ? monitorRanges : monitorRanges.slice(0, 3)
                  }
                  onChange={(r) => {
                    monitorRange.set(r);
                    navigate({
                      to: ".",
                      search: (s) => ({
                        ...s,
                        range: r,
                        from: undefined,
                        to: undefined,
                      }),
                      replace: true,
                      resetScroll: false,
                    });
                  }}
                />
              </span>
            </div>
          )}
          {lanes &&
            (signals ? (
              <SignalLanes signals={signals} picked={picked} onPick={pick} />
            ) : error ? (
              <ErrorBlock error={error} onRetry={retry} />
            ) : (
              <div style={{ height }} />
            ))}
        </div>
        <TabStrip label="Monitor">
          {viewsFor(view).map(({ label, to, key }) => (
            <Link
              key={to}
              to={to}
              params={{ org, ...ref }}
              activeOptions={{
                exact: label === "Logs",
                includeSearch: false,
              }}
              title={`${label} (${key.toUpperCase()})`}
            >
              {label}
              {label === "Errors" && (
                <ErrorCount
                  count={issues?.filter((i) => seenIn(i, picked)).length}
                />
              )}
              {label === "Resources" && uptime && <Warning {...uptime} />}
            </Link>
          ))}
        </TabStrip>
      </div>
      {logs ? (
        <Outlet />
      ) : (
        <Page>
          <Outlet />
        </Page>
      )}
    </>
  );
}
