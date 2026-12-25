import { Link } from "@tanstack/react-router";
import { useState } from "react";
import type { ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { SectionHead } from "../../ui/kit";
import { RangeSwitch } from "../stats/parts";
import { useFailingRelease } from "./FailingRelease";
import { Plot } from "./Plot";
import { monitorRange, rangeText, shownRange } from "./range";
import type { Span } from "./signals";
import { type Signal, useSignals } from "./useSignals";
import { monitorViews } from "./views";

const [logs, requests, outgoing, , errors, resources] = monitorViews;
const opens: Record<Signal["key"], string> = {
  requests: requests.to,
  failed: errors.to,
  time: requests.to,
  cpu: resources.to,
  memory: resources.to,
  out: outgoing.to,
  refused: outgoing.to,
};
const ranges = ["3h", "24h", "7d"] as const;

/**
 * A service's signals on its Overview, side by side: each a figure, how
 * it compares with before the newest release (or the one that made
 * requests fail), and its line with the
 * releases marked. Each opens the view of Monitor that explains it.
 */
export function OverviewSignals({
  serviceRef: ref,
}: {
  serviceRef: ServiceRef;
}) {
  const org = useOrg();
  const [picked, setPicked] = useState(monitorRange.get);
  const range = shownRange(picked, false);
  const {
    signals: data,
    error,
    retry,
  } = useSignals(ref, range, true, "memory");
  const failing = useFailingRelease(ref)?.release.number;
  const at = Math.max(
    0,
    data?.markers.findIndex((m) => m.short === `r${failing}`) ?? 0,
  );
  const release = data?.markers[at];
  const [from, to] = data?.span ?? [0, 1];
  const before: Span | undefined = release && [
    data.markers[at + 1]?.t ?? from,
    release.t,
  ];
  return (
    <section aria-labelledby="signals">
      <SectionHead
        id="signals"
        right={
          <RangeSwitch
            value={range}
            options={ranges}
            onChange={(r) => {
              monitorRange.set(r);
              setPicked(r);
            }}
          />
        }
      >
        {rangeText[range]}
      </SectionHead>
      {error && !data && <ErrorBlock error={error} onRetry={retry} />}
      <div
        hidden={!!error && !data}
        className={`grid min-h-[134px] grid-cols-2 border-y border-line ${data?.signals.length === 2 ? "" : "@3xl:grid-cols-4"}`}
      >
        {data?.signals.map((s, i) => {
          const now = s.over(release ? [release.t, to] : data.span);
          const was = before && s.over(before);
          return (
            <Link
              key={s.key}
              to={opens[s.key] ?? logs.to}
              params={{ org, ...ref }}
              search={{ range }}
              className={`flex min-w-0 flex-col gap-0.5 border-soft py-2.5 text-fg no-underline hover:bg-hover @3xl:px-3.5 ${i % 2 ? "border-l pl-3.5" : "pr-3.5"} ${i > 1 ? "border-t @3xl:border-t-0" : ""} ${i > 0 ? "@3xl:border-l" : "@3xl:pl-0"}`}
            >
              <span className="text-xs text-mut">{s.label}</span>
              <span className="whitespace-nowrap tabular-nums">
                {now ? (
                  <>
                    <b className={`text-lg font-semibold ${now.tone ?? ""}`}>
                      {now.value}
                    </b>{" "}
                    <span className="text-xs text-mut">{now.of}</span>
                  </>
                ) : (
                  <span className="text-lg text-mut">·</span>
                )}
              </span>
              <span className="relative mt-1.5 block h-11">
                <Plot signal={s} />
                {data.markers.map((m) => (
                  <span
                    key={m.label}
                    title={m.label}
                    className="absolute inset-y-0 border-l border-dashed border-dash"
                    style={{ left: `${((m.t - from) / (to - from)) * 100}%` }}
                  />
                ))}
              </span>
              <span className="truncate text-xs text-mut tabular-nums">
                {release
                  ? was
                    ? `was ${was.value} before ${release.short}`
                    : `since ${release.short}`
                  : "no release in this time"}
              </span>
            </Link>
          );
        })}
      </div>
    </section>
  );
}
