import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { Panel } from "../../ui/kit";
import {
  type Filter,
  type SiteEvent,
  type StatsRange,
  siteEventPropsQuery,
  siteEventsQuery,
} from "./data";
import { count, delta, filled, Spark } from "./parts";

// A site's custom events (ADR 0121): each event dock.track sent, its
// count over the range and change against the range before, and beside
// them one event's properties, a tab per key with its values by count.

export function EventsView({
  project,
  site,
  range,
  filters,
  event,
  onEvent,
}: {
  project: string;
  site: string;
  range: StatsRange;
  filters: Filter[];
  /** The event whose properties show; the most frequent if none. */
  event?: string;
  onEvent: (event: string) => void;
}) {
  const { data, error, refetch } = useQuery(
    siteEventsQuery(project, site, range, filters),
  );
  if (error) return <ErrorBlock error={error} onRetry={() => refetch()} />;
  if (!data) return <p className="text-mut">Loading…</p>;
  if (!data.store_online)
    return <p className="text-warn-text">{data.store_error}</p>;
  const events = data.events ?? [];
  const notice = data.notice && (
    <p className="text-xs text-mut">{data.notice}</p>
  );
  if (events.length === 0)
    return (
      <div className="flex flex-col gap-2 text-mut">
        {notice}
        <p>No custom events in this range.</p>
        <p>
          A page sends one with{" "}
          <code className="font-mono text-sec">
            dock.track("signup", {"{"} plan: "pro" {"}"})
          </code>
          .
        </p>
      </div>
    );
  const picked = events.find((e) => e.name === event) ?? events[0];
  return (
    <div className="flex flex-col gap-3">
      {notice}
      <div className="grid gap-4 lg:grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)]">
        <Panel>
          <table className="tabular-nums">
            <thead>
              <tr>
                <th>Event</th>
                <th className="w-32 max-sm:hidden">Over time</th>
                <th className="w-20 text-right">Count</th>
                <th className="w-20 text-right">Change</th>
              </tr>
            </thead>
            <tbody>
              {events.map((e) => (
                <EventRow
                  key={e.name}
                  e={e}
                  values={filled(
                    e.series ?? [],
                    data.from,
                    data.to,
                    data.bucket,
                  )}
                  picked={e.name === picked?.name}
                  compared={data.compared}
                  onPick={() => onEvent(e.name)}
                />
              ))}
            </tbody>
          </table>
        </Panel>
        {picked && (
          <Props
            // A new event starts on its first property.
            key={picked.name}
            project={project}
            site={site}
            event={picked.name}
            range={range}
            filters={filters}
          />
        )}
      </div>
    </div>
  );
}

/** One event, picked to show its properties. */
function EventRow({
  e,
  values,
  picked,
  compared,
  onPick,
}: {
  e: SiteEvent;
  values: number[];
  picked: boolean;
  /** Whether the range before was read: without it, no change shows. */
  compared: boolean;
  onPick: () => void;
}) {
  const change = compared ? delta(e.count, e.previous) : undefined;
  return (
    <tr
      aria-selected={picked}
      className={picked ? "bg-info/8" : "hover:bg-hover"}
    >
      <td className="max-w-0 truncate font-mono">
        <button
          type="button"
          onClick={onPick}
          className="w-full truncate text-left"
          title={e.name}
        >
          {e.name}
        </button>
      </td>
      <td className="max-sm:hidden">
        <Spark values={values} className="block h-5 w-28" />
      </td>
      <td className="text-right">{count(e.count)}</td>
      <td
        className={`text-right ${!change || change.quiet ? "text-mut" : change.up ? "text-ok" : "text-fail"}`}
        title={change?.long}
      >
        {change?.text ?? (compared && !e.previous ? "new" : "-")}
      </td>
    </tr>
  );
}

/** An event's properties: a tab per key, its values by count. */
function Props({
  project,
  site,
  event,
  range,
  filters,
}: {
  project: string;
  site: string;
  event: string;
  range: StatsRange;
  filters: Filter[];
}) {
  const { data, error, refetch } = useQuery(
    siteEventPropsQuery(project, site, event, range, filters),
  );
  const [key, setKey] = useState<string>();
  if (error) return <ErrorBlock error={error} onRetry={() => refetch()} />;
  const props = data?.props ?? [];
  const keys = [...new Set(props.map((p) => p.key))];
  const shown = key !== undefined && keys.includes(key) ? key : keys[0];
  const rows = props.filter((p) => p.key === shown);
  const most = Math.max(1, ...rows.map((r) => r.count));
  return (
    <Panel className="flex flex-col gap-2 p-3">
      <h2 className="font-semibold">
        <span className="font-mono">{event}</span>{" "}
        <span className="font-normal text-mut">properties</span>
      </h2>
      {!data && <p className="text-mut">Loading…</p>}
      {data && !data.store_online && (
        <p className="text-warn-text">{data.store_error}</p>
      )}
      {data?.store_online && keys.length === 0 && (
        <p className="text-mut">It carried no properties in this range.</p>
      )}
      {keys.length > 1 && (
        <span className="seg self-start text-xs">
          {keys.map((k) => (
            <button
              key={k}
              type="button"
              aria-pressed={k === shown}
              onClick={() => setKey(k)}
              className="font-mono"
            >
              {k || "(empty)"}
            </button>
          ))}
        </span>
      )}
      {rows.length > 0 && (
        <table className="tabular-nums">
          <thead>
            <tr>
              <th className="font-mono">{shown || "(empty)"}</th>
              <th className="w-20 text-right">Visitors</th>
              <th className="w-20 text-right">Count</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.value}>
                <td className="relative max-w-0 truncate">
                  <span
                    className="absolute inset-y-1 left-0 rounded-xs bg-info/8"
                    style={{ width: `${(r.count / most) * 100}%` }}
                  />
                  <span className="relative font-mono" title={r.value}>
                    {r.value || <span className="text-mut">(empty)</span>}
                  </span>
                </td>
                <td className="text-right text-mut">{count(r.visitors)}</td>
                <td className="text-right">{count(r.count)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Panel>
  );
}
