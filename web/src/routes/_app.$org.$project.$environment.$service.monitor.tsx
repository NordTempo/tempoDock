import {
  createFileRoute,
  Outlet,
  retainSearchParams,
  useMatches,
  useNavigate,
} from "@tanstack/react-router";
import { queries, servicePath, useService } from "../data/queries";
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
import { RangeSwitch } from "../features/stats/parts";
import { ErrorBlock } from "../ui/ErrorBlock";
import { useResizeObserver } from "../ui/hooks";
import { Page } from "../ui/kit";

// What a service's Logs (the index), Requests, Traces, Errors and Resources
// pages share: its signals on one time axis with a line where each release
// went live, over what explains a bump. The range and the stretch picked on
// the charts are in the address (?range=24h&from=…&to=…), hold for every
// one of them, and stay from one service to the next.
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
  const ref = servicePath(Route.useParams());
  const search = Route.useSearch();
  const navigate = useNavigate();
  const view = useService(ref);
  const at = useMatches({ select: (ms) => ms.at(-1)?.routeId });
  const web = view.domains.length > 0;
  const range = shownRange(rangeOf(search), web);
  const picked = pickedSpan(search);
  const { signals, error, retry } = useSignals(ref, range);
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
