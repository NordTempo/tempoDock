import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { queries, useReleaseHistory, useService } from "../../data/queries";
import type { ServiceRef, ServiceStats } from "../../data/types";
import { clock, cpus, day, pct, size } from "../../ui/format";
import { releaseMarkers } from "../service/releaseMarkers";
import { type MonitorRange, plans } from "./range";
import {
  failedShare,
  quantile,
  type Span,
  slices,
  trafficSeries,
} from "./signals";

/** A number to show: the value, and what it is of. */
export type Figure = { value: string; of: string; bad?: boolean };

/** One line of the signals: a value per slice of the range, or a gap. */
export type Signal = {
  key: "requests" | "failed" | "time" | "cpu" | "memory";
  label: string;
  values: (number | undefined)[];
  /** The top of its axis, and how it reads. */
  top: number;
  topText: string;
  /** What it was over a stretch of time; undefined when nothing is known. */
  over: (span: Span) => Figure | undefined;
};

export type Signals = {
  span: Span;
  slices: Span[];
  markers: { t: number; label: string; short: string }[];
  signals: Signal[];
};

const MiB = 1024 * 1024;
const minute = 60_000;
const hour = 60 * minute;
const dayLong = 24 * hour;

type ServiceStatsPoint = ServiceStats["points"][number];

const compact = new Intl.NumberFormat("en-US", {
  notation: "compact",
  maximumFractionDigits: 1,
});

/** A number of milliseconds: "38 ms", "1.2 s". */
export const msText = (ms: number) =>
  ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(1)} s`;

/** A time as a range this long reads it: the clock, with the day past a day. */
export const timeText = (t: number, [from, to]: Span) => {
  const iso = new Date(t).toISOString();
  return to - from > 25 * 60 * minute
    ? `${day(iso)} ${clock(iso)}`
    : clock(iso);
};

const mean = (points: { t: number; v: number }[], [from, to]: Span) => {
  let sum = 0;
  let n = 0;
  for (const p of points) {
    if (p.t < from || p.t >= to) continue;
    sum += p.v;
    n++;
  }
  return n ? sum / n : undefined;
};

const highest = (values: (number | undefined)[]) =>
  Math.max(0, ...values.map((v) => v ?? 0));

/**
 * A service's signals over a range that ends now, on one time axis: for
 * one with a domain what its requests did (how many, how many failed,
 * how long they took) and CPU, for any other CPU and memory; with when
 * each release went live. Live once its numbers are here; `error` says why
 * they aren't, and `retry` asks again.
 */
export function useSignals(
  ref: ServiceRef,
  range: MonitorRange,
): { signals?: Signals; error: Error | null; retry: () => void } {
  const { service, domains } = useService(ref);
  const releases = useReleaseHistory(ref);
  const plan = plans[range];
  const web = domains.length > 0;
  const traffic = useQuery({
    ...queries.serviceTraffic(ref, plan.traffic),
    enabled: web,
  });
  const lastDay = useQuery({
    ...queries.serviceTraffic(ref, "24h"),
    enabled: web,
  });
  const stats = useQuery(queries.serviceStats(ref, plan.stats));
  const now = Math.max(traffic.dataUpdatedAt, stats.dataUpdatedAt);
  const { data: requests } = traffic;
  const { data: recent, dataUpdatedAt: recentAt } = lastDay;
  const { data: usage } = stats;
  const share = service.effective_cpus || 1;
  const limit = service.effective_memory_mb * MiB;
  const cores = service.effective_cpus
    ? `of ${cpus(service.effective_cpus)}`
    : "of a core";

  const signals = useMemo((): Signals | undefined => {
    if (!usage || (web && !(requests && recent))) return;
    const start = now - plan.ms;
    const span: Span = [start - (start % plan.step), now];
    const parts = slices(span, plan.step);
    const base = {
      span,
      slices: parts,
      markers: releaseMarkers(releases, span[0]),
    };
    const series = (pick: (p: ServiceStatsPoint) => number) =>
      usage.points.map((p) => ({ t: Date.parse(p.time), v: pick(p) }));
    const cpu = series((p) => p.cpu_percent / share);
    const cpuValues = parts.map((s) => mean(cpu, s));
    const cpuTop = Math.max(5, highest(cpuValues) * 1.1);
    const cpuSignal: Signal = {
      key: "cpu",
      label: "CPU",
      values: cpuValues,
      top: cpuTop,
      topText: pct(cpuTop),
      over: (s) => {
        const v = mean(cpu, s);
        return v === undefined ? undefined : { value: pct(v), of: cores };
      },
    };
    if (!requests || !recent) {
      const memory = series((p) => p.memory_bytes);
      const values = parts.map((s) => mean(memory, s));
      const top = Math.max(MiB, highest(values) * 1.1);
      return {
        ...base,
        signals: [
          cpuSignal,
          {
            key: "memory" as const,
            label: "Memory",
            values,
            top,
            topText: size(top),
            over: (s: Span) => {
              const v = mean(memory, s);
              return v === undefined
                ? undefined
                : { value: size(v), of: limit ? `of ${size(limit)}` : "" };
            },
          },
        ],
      };
    }

    const { points, latency_bounds_ms } = requests;
    const bounds = latency_bounds_ms ?? [];
    const fine =
      plan.traffic === "24h"
        ? 0
        : Math.ceil((recentAt - dayLong) / hour) * hour;
    const { over } = trafficSeries(points, recent.points, fine, now);
    const each = parts.map(over);
    const perMinute = ({ requests, minutes }: ReturnType<typeof over>) =>
      minutes < 2 ? undefined : requests / minutes;
    const rate = each.map(perMinute);
    const failed = each.map(failedShare);
    const time = each.map((s) => quantile(s.latency, bounds, 0.95));
    const rateTop = Math.max(1, highest(rate) * 1.1);
    const failedTop = Math.max(5, Math.min(100, highest(failed) * 1.1));
    const timeTop = Math.max(50, highest(time) * 1.1);
    return {
      ...base,
      signals: [
        {
          key: "requests" as const,
          label: "Requests",
          values: rate,
          top: rateTop,
          topText: compact.format(rateTop),
          over: (s: Span) => {
            const v = perMinute(over(s));
            return v === undefined
              ? undefined
              : { value: compact.format(v), of: "per min" };
          },
        },
        {
          key: "failed" as const,
          label: "Failed (5xx)",
          values: failed,
          top: failedTop,
          topText: pct(failedTop),
          over: (s: Span) => {
            const v = failedShare(over(s));
            return v === undefined
              ? undefined
              : { value: pct(v), of: "of requests", bad: v >= 1 };
          },
        },
        {
          key: "time" as const,
          label: "Response time",
          values: time,
          top: timeTop,
          topText: msText(timeTop),
          over: (s: Span) => {
            const v = quantile(over(s).latency, bounds, 0.95);
            return v === undefined
              ? undefined
              : { value: msText(v), of: "p95" };
          },
        },
        cpuSignal,
      ],
    };
  }, [
    usage,
    requests,
    recent,
    recentAt,
    web,
    now,
    plan,
    releases,
    share,
    limit,
    cores,
  ]);
  const failed = [traffic, lastDay, stats].filter((q) => q.error && !q.data);
  return {
    signals,
    error: failed[0]?.error ?? null,
    retry: () => {
      for (const q of failed) void q.refetch();
    },
  };
}
