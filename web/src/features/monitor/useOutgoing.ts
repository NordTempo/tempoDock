import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { type Outgoing, outgoingQuery } from "../../data/outgoing";
import { queries, useReleaseHistory, useService } from "../../data/queries";
import type { ServiceRef } from "../../data/types";
import { pct } from "../../ui/format";
import { releaseMarkers } from "../service/releaseMarkers";
import { type MonitorSearch, outgoingFilter, plans, rangeOf } from "./range";
import {
  minutesFrom,
  outgoingSeries,
  type Span,
  slices,
  trafficSeries,
} from "./signals";
import { highest, rateSignal, type Signals, timeSignal } from "./useSignals";

const minute = 60_000;

/** Whether a service sends traces, or did and has been idle since. */
export const sendsTraces = ({ tracing, counted_since }: Outgoing) =>
  tracing === "traced" || (tracing === "silent" && !!counted_since);

/**
 * The charts of Monitor's Outgoing view: the requests a service made to
 * other sites, or to one host, how many were refused and how long they
 * took. Above them, for a service with a domain, the requests that came
 * in, on the same time axis. Not `enabled`, it asks for nothing.
 */
export function useOutgoing(
  ref: ServiceRef,
  search: MonitorSearch & { host?: string },
  enabled: boolean,
): {
  signals?: Signals;
  /** False for a service whose requests Dock can't see. */
  seen: boolean;
  error: Error | null;
  retry: () => void;
} {
  const { domains } = useService(ref);
  const releases = useReleaseHistory(ref);
  const range = rangeOf(search);
  const plan = plans[range];
  const filter = outgoingFilter({ range, host: search.host });
  const both = domains.length > 0 && !filter.host;
  const out = useQuery({ ...outgoingQuery(ref, filter), enabled });
  const traffic = useQuery({
    ...queries.serviceTraffic(ref, plan.traffic),
    enabled: enabled && both,
  });
  const lastDay = useQuery({
    ...queries.serviceTraffic(ref, "24h"),
    enabled: enabled && both,
  });
  const { data: sent } = out;
  const { data: came } = traffic;
  const { data: recent, dataUpdatedAt: recentAt } = lastDay;
  const now = Math.floor(out.dataUpdatedAt / minute) * minute;

  const signals = useMemo((): Signals | undefined => {
    if (!sent || (both && !(came && recent))) return;
    const step = Math.max(plan.step, sent.resolution_seconds * 1000);
    const start = now - plan.ms;
    const span: Span = [start - (start % step), now];
    const parts = slices(span, step);
    const base = {
      span,
      slices: parts,
      markers: releaseMarkers(releases, span[0]),
    };
    const over = outgoingSeries(
      sent.points,
      sent.resolution_seconds * 1000,
      now,
    );
    if (!over(span).requests) return { ...base, signals: [] };
    const share = (s: Span) => {
      const { requests, refused } = over(s);
      return requests ? (refused / requests) * 100 : undefined;
    };
    const refused = parts.map(share);
    const top = Math.max(5, Math.min(100, highest(refused) * 1.1));
    const incoming =
      came &&
      recent &&
      both &&
      trafficSeries(
        came.points,
        recent.points,
        minutesFrom(plan.traffic, recentAt),
        now,
      );
    return {
      ...base,
      signals: [
        ...(incoming
          ? [rateSignal("requests", "Requests in", parts, incoming.over)]
          : []),
        rateSignal("out", "Requests out", parts, over),
        {
          key: "refused",
          label: "Refused",
          values: refused,
          top,
          topText: pct(top),
          over: (s) => {
            const v = share(s);
            return v === undefined
              ? undefined
              : {
                  value: pct(v),
                  of: "429, 403",
                  tone: v >= 1 ? "text-warn" : undefined,
                };
          },
        },
        timeSignal(parts, over, sent.latency_bounds_ms ?? []),
      ],
    };
  }, [sent, came, recent, recentAt, both, now, plan, releases]);
  const failed = [out, traffic, lastDay].filter((q) => q.error && !q.data);
  return {
    signals,
    seen: !sent || sent.points.length > 0 || sendsTraces(sent),
    error: failed[0]?.error ?? null,
    retry: () => {
      for (const q of failed) void q.refetch();
    },
  };
}
