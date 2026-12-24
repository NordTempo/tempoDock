import { useQuery, useSuspenseQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import {
  type TraceFilter,
  type TraceSummary,
  traceQuery,
  tracesQuery,
} from "../../data/traces";
import type { ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { clockSec } from "../../ui/format";
import { ErrorText } from "../../ui/kit";
import { ms } from "./format";
import { TracingOff } from "./TracingOff";
import { INLINE_SPANS, SpanDetails, Waterfall } from "./Waterfall";

// Monitor's Traces view (ADR 0075, mock B): the service's traces, each

const kept = {
  sampled: "text-mut",
  slow: "text-warn-text",
  error: "text-fail",
  forced: "text-mut",
} as const;

export function TracesView({
  serviceRef,
  filter,
  onFilter,
}: {
  serviceRef: ServiceRef;
  filter: TraceFilter;
  onFilter: (next: TraceFilter) => void;
}) {
  const { data: list } = useSuspenseQuery(tracesQuery(serviceRef, filter));
  const [open, setOpen] = useState<string>();
  const longest = Math.max(1, ...list.traces.map((t) => t.duration_ms));
  const only = filter.host ? "refused" : "errors";
  if (list.tracing_off) return <TracingOff what="Traces" />;
  return (
    <section aria-label="Traces" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 text-xs">
        <fieldset className="seg -ml-[9px]" aria-label="Order">
          <button
            type="button"
            aria-pressed={!filter.slowest}
            onClick={() => onFilter({ ...filter, slowest: false })}
          >
            Newest
          </button>
          <button
            type="button"
            aria-pressed={!!filter.slowest}
            onClick={() => onFilter({ ...filter, slowest: true })}
          >
            Slowest
          </button>
        </fieldset>
        <label className="flex items-center gap-1.5 text-sec">
          <input
            type="checkbox"
            className="accent-fg"
            checked={!!filter[only]}
            onChange={(e) => onFilter({ ...filter, [only]: e.target.checked })}
          />
          {filter.host ? "Refused only" : "Failed only"}
        </label>
        {filter.host && (
          <button
            type="button"
            className="btn sm"
            onClick={() =>
              onFilter({ ...filter, host: undefined, refused: undefined })
            }
          >
            to {filter.host} ×
          </button>
        )}
        {filter.release && (
          <button
            type="button"
            className="btn sm"
            onClick={() => onFilter({ ...filter, release: undefined })}
          >
            r{filter.release} ×
          </button>
        )}
        {filter.route && (
          <button
            type="button"
            className="btn sm"
            onClick={() => onFilter({ ...filter, route: undefined })}
          >
            {filter.route} ×
          </button>
        )}
      </div>
      {list.traces.length === 0 ? (
        <p className="text-mut">
          {filter.host
            ? `No traced calls to ${filter.host} in this time. Dock counts every call and keeps the traces of some.`
            : "No traces in this time. Requests to the service's domains are traced while tracing is on, and apps with an OpenTelemetry SDK add their own spans."}
        </p>
      ) : (
        <div className="panel overflow-x-auto">
          <table className="tabular-nums">
            <thead>
              <tr>
                <th className="max-sm:hidden">At</th>
                <th>Request</th>
                <th>Duration</th>
                <th className="text-right">Status</th>
                <th className="max-md:hidden">Release</th>
                <th className="max-md:hidden" title="Why this trace was kept">
                  Kept
                </th>
                <th className="max-md:hidden">Trace</th>
                <th>
                  <span className="sr-only">Open</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.traces.map((t) => (
                <TraceRow
                  key={t.span}
                  trace={t}
                  serviceRef={serviceRef}
                  open={open === t.span}
                  longest={longest}
                  onOpen={() => setOpen(open === t.span ? undefined : t.span)}
                  onRoute={
                    filter.host
                      ? undefined
                      : (route) => onFilter({ ...filter, route })
                  }
                />
              ))}
            </tbody>
          </table>
        </div>
      )}
      {list.more && (
        <p className="text-xs text-faint">
          More traces match; pick a shorter time or the filters.
        </p>
      )}
    </section>
  );
}

/** A status's color: a call the other site refused is amber, a failure red. */
export const statusTone = (t: TraceSummary) =>
  t.http_status === 403 || t.http_status === 429
    ? "text-warn"
    : t.error
      ? "text-fail"
      : "text-sec";

function TraceRow({
  trace: t,
  serviceRef,
  open,
  longest,
  onOpen,
  onRoute,
}: {
  trace: TraceSummary;
  serviceRef: ServiceRef;
  open: boolean;
  longest: number;
  onOpen: () => void;
  onRoute?: (route: string) => void;
}) {
  const status = t.http_status
    ? String(t.http_status)
    : t.error
      ? "error"
      : "ok";
  return (
    <>
      <tr
        className={`cursor-pointer hover:bg-hover ${open ? "bg-sel" : ""}`}
        onClick={onOpen}
      >
        <td className="text-mut max-sm:hidden">{clockSec(t.start)}</td>
        <td className="w-full max-w-0 min-w-[130px] truncate font-mono max-sm:break-words max-sm:whitespace-normal">
          <button
            type="button"
            aria-expanded={open}
            title={t.name}
            className="max-w-full truncate text-left max-sm:whitespace-normal"
            onClick={(e) => {
              e.stopPropagation();
              onOpen();
            }}
          >
            {t.route ? `${t.method ?? ""} ${t.route}`.trim() : t.name}
          </button>
          <span className="block font-sans text-xs text-mut sm:hidden">
            {clockSec(t.start)}
          </span>
        </td>
        <td className="whitespace-nowrap">
          <span
            className={`mr-2 inline-block h-1.5 rounded-xs align-middle max-sm:hidden ${t.error ? "bg-fail" : "bg-info/55"}`}
            style={{
              width: `${Math.max(2, (t.duration_ms / longest) * 80)}px`,
            }}
          />
          {ms(t.duration_ms)}
        </td>
        <td className={`text-right ${statusTone(t)}`}>{status}</td>
        <td className="text-mut max-md:hidden">
          {t.release ? `r${t.release}` : ""}
        </td>
        <td className={`max-md:hidden ${kept[t.kept]}`}>{t.kept}</td>
        <td className="font-mono text-mut max-md:hidden">
          {t.trace.slice(0, 8)}
        </td>
        <td aria-hidden className="w-px text-right text-faint">
          {open ? "▾" : "›"}
        </td>
      </tr>
      {open && (
        <tr>
          <td colSpan={8} className="p-0">
            <OpenTrace serviceRef={serviceRef} summary={t} onRoute={onRoute} />
          </td>
        </tr>
      )}
    </>
  );
}

function OpenTrace({
  serviceRef,
  summary,
  onRoute,
}: {
  serviceRef: ServiceRef;
  summary: TraceSummary;
  onRoute?: (route: string) => void;
}) {
  const { route } = summary;
  const org = useOrg();
  const { data, error, isPending } = useQuery(
    traceQuery(serviceRef, summary.trace, summary.start),
  );
  const [span, setSpan] = useState<string>();
  if (error)
    return (
      <div className="px-3 py-2">
        <ErrorText error={error} />
      </div>
    );
  if (isPending)
    return <p className="px-3 py-2 text-xs text-mut">Reading the trace…</p>;
  const full = (
    <Link
      className="btn sm no-underline"
      to="/$org/$project/$environment/$service/monitor/traces/$trace"
      params={{ org, ...serviceRef, trace: summary.trace }}
      search={{ at: summary.start }}
    >
      Open full trace
    </Link>
  );
  return (
    <div className="flex flex-col gap-2 py-2 pl-3">
      <Waterfall
        trace={data}
        limit={INLINE_SPANS}
        selected={span}
        onSelect={setSpan}
        details={(s) => <SpanDetails span={s} trace={summary.trace} />}
      />
      <div className="flex flex-wrap gap-2">
        {full}
        {route && onRoute && (
          <button
            type="button"
            className="btn sm"
            onClick={() => onRoute(route)}
          >
            Only {route}
          </button>
        )}
      </div>
    </div>
  );
}
