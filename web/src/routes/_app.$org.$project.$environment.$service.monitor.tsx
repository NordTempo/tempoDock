import { useQuery } from "@tanstack/react-query";
import {
  createFileRoute,
  Link,
  Outlet,
  retainSearchParams,
  useMatches,
  useNavigate,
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
import { timeText, useSignals } from "../features/monitor/useSignals";
import { viewsFor } from "../features/monitor/views";
import { RangeSwitch } from "../features/stats/parts";
import { useOrg } from "../shell/location";
import { ErrorBlock } from "../ui/ErrorBlock";
import { useResizeObserver } from "../ui/hooks";
import { Page } from "../ui/kit";

// A service's Monitor tab: its signals on one time axis with a line where
// each release went live, and under them what explains a bump: Logs (the
// index), Requests, Traces, Errors or Resources, each its own route. The
// range and the stretch picked on the charts are in the address
// (?range=24h&from=…&to=…), hold for every view, and stay from one
// service to the next.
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

const count = new Intl.NumberFormat("en-US");

function Monitor() {
  const org = useOrg();
  const ref = servicePath(Route.useParams());
  const search = Route.useSearch();
  const navigate = useNavigate();
  const view = useService(ref);
  const at = useMatches({ select: (ms) => ms.at(-1)?.routeId });
  const web = view.domains.length > 0;
  const range = shownRange(rangeOf(search), web);
  const picked = pickedSpan(search);
  const { signals, error, retry } = useSignals(ref, range);
  const errors = useQuery({ ...errorsQuery(ref), enabled: web }).data;
  const logs = at === "/_app/$org/$project/$environment/$service/monitor/";
  const resources = at?.endsWith("/monitor/resources");
  const bar = useResizeObserver<HTMLDivElement>((el) =>
    document.documentElement.style.setProperty(
      "--monitor-height",
      `${el.offsetHeight}px`,
    ),
  );
  const measured =
    !signals ||
    signals.signals.some((s) => s.values.some((v) => v !== undefined));
  const lanes = measured && !(resources && !web);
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
  const issues = errors?.issues ?? [];
  const counts: Partial<Record<string, number>> = {
    Errors: errors && issues.filter((i) => seenIn(i, picked)).length,
  };

  return (
    <>
      <div
        ref={bar}
        className={`z-[5] flex-none bg-page ${logs ? "monitor-stuck" : ""}`}
      >
        <div className="mx-auto w-full max-w-page px-4 pt-2 sm:px-7">
          {measured && (
            <div className="flex min-h-8 flex-wrap items-center gap-x-3">
              <h2 className="font-semibold">
                {picked
                  ? `${timeText(picked[0], signals?.span ?? picked)} to ${timeText(picked[1], signals?.span ?? picked)}`
                  : rangeText[range]}
              </h2>
              {picked ? (
                <button
                  type="button"
                  className="btn sm"
                  onClick={() => pick(undefined)}
                >
                  Show all {range}
                </button>
              ) : (
                lanes && (
                  <span className="text-xs text-mut max-md:hidden">
                    Drag over the charts to pick a time
                  </span>
                )
              )}
              <span className="ml-auto text-xs">
                <RangeSwitch
                  value={range}
                  options={web ? monitorRanges : monitorRanges.slice(0, 3)}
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
              <div className={web ? "h-[211px]" : "h-[127px]"} />
            ))}
        </div>
        <div className="border-b border-line lg:hidden">
          <div className="mx-auto w-full max-w-page px-4 sm:px-7">
            <nav aria-label="Monitor" className="seg views">
              {viewsFor(view).map((v) => (
                <Link
                  key={v.to}
                  to={v.to}
                  params={{ org, ...ref }}
                  activeOptions={{
                    exact: v.label === "Logs",
                    includeSearch: false,
                  }}
                  title={`${v.label} (${v.key.toUpperCase()})`}
                >
                  {v.label}
                  {counts[v.label] !== undefined && (
                    <span className="ml-1.5 text-mut tabular-nums">
                      {count.format(counts[v.label] ?? 0)}
                    </span>
                  )}
                  {v.label === "Resources" && view.uptime?.state === "down" && (
                    <span className="ml-1.5 text-warn">▲ down</span>
                  )}
                </Link>
              ))}
            </nav>
          </div>
        </div>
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
