import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { queries, useReleaseHistory, useService } from "../../data/queries";
import type { ServiceRef, ServiceStats } from "../../data/types";
import { clock, cpus, day, pct, size } from "../../ui/format";
import { releaseMarkers } from "../service/releaseMarkers";
import { type MonitorRange, plans } from "./range";
import {
  failedShare,
  minutesFrom,
  perMinute,
  quantile,
  type Span,
  slices,
  trafficSeries,
} from "./signals";

/** A number to show: the value, what it is of, and its color when it isn't fine. */
export type Figure = {
  value: string;
  of: string;
  tone?: "text-fail" | "text-warn";
};

/** One line of the signals: a value per slice of the range, or a gap. */
export type Signal = {
  key: "requests" | "failed" | "time" | "cpu" | "memory" | "out" | "refused";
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

type ServiceStatsPoint = ServiceStats["points"][number];

const compact = new Intl.NumberFormat("en-US", { notation: "compact" });

/** Requests a minute, to two digits below 100: "6.4", "37", "270", "1.2K". */
export const rateText = (perMinute: number) => compact.format(perMinute);

/** A number of milliseconds: "38 ms", "1.2 s". */
export const msText = (ms: number) =>
  Math.round(ms) < 1000
    ? `${Math.round(ms)} ms`
    : `${(ms / 1000).toFixed(1)} s`;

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

/** The most of a signal's values. */
export const highest = (values: (number | undefined)[]) =>
  Math.max(0, ...values.map((v) => v ?? 0));

/** Requests a minute as a signal. */
export function rateSignal(
  key: "requests" | "out",
  label: string,
  parts: Span[],
  over: (span: Span) => { requests: number; minutes: number },
): Signal {
  const values = parts.map((s) => perMinute(over(s)));
  const top = Math.max(1, highest(values) * 1.1);
  return {
    key,
    label,
    values,
    top,
    topText: rateText(top),
    over: (s) => {
      const v = perMinute(over(s));
      return v === undefined
        ? undefined
        : { value: rateText(v), of: "per min" };
    },
  };
}

/** How long 95% of requests took at most, as a signal. */
export function timeSignal(
  parts: Span[],
  over: (span: Span) => { latency: number[] },
  bounds: number[],
): Signal {
  const p95 = (s: Span) => quantile(over(s).latency, bounds, 0.95);
  const values = parts.map(p95);
  const top = Math.max(50, highest(values) * 1.1);
  return {
    key: "time",
    label: "Response time",
    values,
    top,
    topText: msText(top),
    over: (s) => {
      const v = p95(s);
      return v === undefined ? undefined : { value: msText(v), of: "p95" };
    },
  };
}

/**
 * A service's signals over a range that ends now, on one time axis: for
 * one with a domain its requests, how many failed and CPU, with how long
 * they took (`extra` "time") or its memory ("memory"); for any other CPU
 * and memory; with when each release went live. Live once its numbers are
 * here; `error` says why they aren't, and `retry` asks again. Not
 * `enabled`, it asks for nothing.
 */
export function useSignals(
  ref: ServiceRef,
  range: MonitorRange,
  enabled: boolean,
  extra: "time" | "memory",
): { signals?: Signals; error: Error | null; retry: () => void } {
  const { service, domains } = useService(ref);
  const releases = useReleaseHistory(ref);
  const plan = plans[range];
  const web = domains.length > 0;
  const traffic = useQuery({
    ...queries.serviceTraffic(ref, plan.traffic),
    enabled: enabled && web,
  });
  const lastDay = useQuery({
    ...queries.serviceTraffic(ref, "24h"),
    enabled: enabled && web,
  });
  const stats = useQuery({
    ...queries.serviceStats(ref, plan.stats),
    enabled,
  });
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
    const memory = series((p) => p.memory_bytes);
    const memoryValues = parts.map((s) => mean(memory, s));
    const memoryTop = Math.max(MiB, highest(memoryValues) * 1.1);
    const memorySignal: Signal = {
      key: "memory",
      label: "Memory",
      values: memoryValues,
      top: memoryTop,
      topText: size(memoryTop),
      over: (s) => {
        const v = mean(memory, s);
        return v === undefined
          ? undefined
          : { value: size(v), of: limit ? `of ${size(limit)}` : "" };
      },
    };
    if (!requests || !recent)
      return { ...base, signals: [cpuSignal, memorySignal] };

    const { points, latency_bounds_ms } = requests;
    const bounds = latency_bounds_ms ?? [];
    const fine = minutesFrom(plan.traffic, recentAt);
    const { over } = trafficSeries(points, recent.points, fine, now);
    const each = parts.map(over);
    const failed = each.map(failedShare);
    const failedTop = Math.max(5, Math.min(100, highest(failed) * 1.1));
    return {
      ...base,
      signals: [
        rateSignal("requests", "Requests", parts, over),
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
              : {
                  value: pct(v),
                  of: "of requests",
                  tone: v >= 1 ? "text-fail" : undefined,
                };
          },
        },
        ...(extra === "time"
          ? [timeSignal(parts, over, bounds), cpuSignal]
          : [cpuSignal, memorySignal]),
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
    extra,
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
