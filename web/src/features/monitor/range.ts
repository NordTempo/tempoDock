import type { OutgoingFilter } from "../../data/outgoing";
import { remembered } from "../../data/remembered.ts";
import type { StatsRange, TrafficRange } from "../../data/types";
import { type Span, touched } from "./signals.ts";

const minute = 60_000;
const hour = 60 * minute;

/**
 * Each range Monitor shows, ending now: how long, how much one point of
 * its charts covers, and which of the API's ranges has it (resources are
 * kept for 7 days, requests for 30).
 */
export const plans = {
  "3h": { ms: 3 * hour, step: 2 * minute, traffic: "24h", stats: "24h" },
  "24h": { ms: 24 * hour, step: 10 * minute, traffic: "24h", stats: "24h" },
  "7d": { ms: 7 * 24 * hour, step: hour, traffic: "7d", stats: "7d" },
  "30d": { ms: 30 * 24 * hour, step: 6 * hour, traffic: "30d", stats: "7d" },
} as const satisfies Record<
  string,
  { ms: number; step: number; traffic: TrafficRange; stats: StatsRange }
>;

export type MonitorRange = keyof typeof plans;

export const monitorRanges = [
  "3h",
  "24h",
  "7d",
  "30d",
] as const satisfies readonly MonitorRange[];

export const rangeText: Record<MonitorRange, string> = {
  "3h": "Last 3 hours",
  "24h": "Last 24 hours",
  "7d": "Last 7 days",
  "30d": "Last 30 days",
};

/** A service's range last picked on this browser, 3h until one is. */
export const monitorRange = remembered("monitor.range", monitorRanges, "3h");

/**
 * The search every Monitor view shares: the range, and the part of it
 * picked on the charts (ms, the end exclusive).
 */
export type MonitorSearch = {
  range?: MonitorRange;
  from?: number;
  to?: number;
};

const isTime = (ms: unknown): ms is number =>
  typeof ms === "number" && Number.isFinite(ms) && Math.abs(ms) <= 8.64e15;

/** Reads Monitor's shared search, dropping what isn't valid. */
export const monitorSearch = ({
  range,
  from,
  to,
}: Record<string, unknown>): MonitorSearch => ({
  range: monitorRanges.find((r) => r === range),
  ...(isTime(from) && isTime(to) && from < to
    ? { from, to }
    : { from: undefined, to: undefined }),
});

/** The part of the range that is picked, if one is. */
export const pickedSpan = ({ from, to }: MonitorSearch): Span | undefined =>
  from !== undefined && to !== undefined ? [from, to] : undefined;

/**
 * The range in view: the address's, else the remembered one, or the
 * shortest that reaches back to a picked stretch older than that (a link
 * opened days later).
 */
export function rangeOf(search: MonitorSearch, now = Date.now()) {
  const range = search.range ?? monitorRange.get();
  const reaches = (r: MonitorRange) =>
    search.from === undefined ||
    search.from >= now - plans[r].ms * (1 + 1 / 24);
  if (reaches(range)) return range;
  return monitorRanges.find(reaches) ?? "30d";
}

/** A range as a service can show it: without a domain, 7 days at most. */
export const shownRange = (range: MonitorRange, web: boolean) =>
  range === "30d" && !web ? "7d" : range;

/**
 * When the view starts and ends: the picked stretch, else the range up to
 * now, aligned to its step so asking twice in a row asks the same.
 */
export function viewSpan(search: MonitorSearch): Span {
  const { ms, step } = plans[rangeOf(search)];
  const now = Date.now();
  return pickedSpan(search) ?? touched([now - ms, now], step);
}

/** What Monitor's Outgoing view asks for: its range or picked stretch, and its host. */
export function outgoingFilter(
  search: MonitorSearch & { host?: string },
): OutgoingFilter {
  const { ms, traffic } = plans[rangeOf(search)];
  const [from, to] = pickedSpan(search) ?? [];
  return { range: traffic, ms, from, to, host: search.host };
}
