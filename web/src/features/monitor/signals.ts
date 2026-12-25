import type { OutgoingPoint } from "../../data/outgoing";
import type { Release, TrafficPoint, TrafficRange } from "../../data/types";
import { wentLive } from "../service/releaseMarkers.ts";

/** A stretch of time, ms, the end exclusive. */
export type Span = readonly [from: number, to: number];

/** What a service's domains served over a stretch of time. */
export type Served = {
  requests: number;
  client: number;
  server: number;
  bytes: number;
  /** The time the requests took, summed. */
  ms: number;
  /** Requests per latency bucket (ServiceTraffic.latency_bounds_ms). */
  latency: number[];
};

/** A point and when it starts, ms. */
type Timed<P> = { t: number; point: P };

/**
 * Reads the points' times and puts the oldest first, for `served`. Call it
 * once for all the stretches you add up: parsing the times is what costs.
 */
export const timed = <P extends { time: string }>(points: P[]): Timed<P>[] =>
  points
    .map((point) => ({ t: Date.parse(point.time), point }))
    .sort((a, b) => a.t - b.t);

/** The points (from `timed`) that start in [from, to). */
function within<P>(points: Timed<P>[], [from, to]: Span) {
  const firstAt = (t: number) => {
    let lo = 0;
    let hi = points.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if ((points[mid]?.t ?? t) < t) lo = mid + 1;
      else hi = mid;
    }
    return lo;
  };
  return points.slice(firstAt(from), firstAt(to));
}

/** Adds up the traffic points that start in [from, to). */
export function served(points: Timed<TrafficPoint>[], span: Span): Served {
  const sum: Served = {
    requests: 0,
    client: 0,
    server: 0,
    bytes: 0,
    ms: 0,
    latency: [],
  };
  for (const { point: p } of within(points, span)) {
    sum.requests += p.requests;
    sum.client += p.status_4xx;
    sum.server += p.status_5xx;
    sum.bytes += p.bytes;
    sum.ms += p.avg_duration_ms * p.requests;
    p.latency?.forEach((n, i) => {
      sum.latency[i] = (sum.latency[i] ?? 0) + n;
    });
  }
  return sum;
}

/** The whole steps a stretch touches. */
export const touched = ([from, to]: Span, step: number): Span => [
  Math.floor(from / step) * step,
  Math.ceil(to / step) * step,
];

const minute = 60_000;
const hour = 60 * minute;

/**
 * The steps of a stretch that are wholly in it, or those it touches when
 * it is shorter than one.
 */
function covered([from, to]: Span, now: number, step: (t: number) => number) {
  const start = Math.ceil(from / step(from)) * step(from);
  const end = to >= now ? to : Math.floor(to / step(to)) * step(to);
  return start < end
    ? ([start, end] as const)
    : touched([from, to], step(from));
}

/**
 * Where a longer range's points turn from hours into the last day's
 * minutes, which stay live; `at` is when those were last added to.
 */
export const minutesFrom = (range: TrafficRange, at: number) =>
  range === "24h" ? 0 : Math.ceil((at - 24 * hour) / hour) * hour;

/**
 * A service's traffic up to `now` as one series: by the minute from
 * `fine` on, by the hour before it. `over` adds up a stretch and says how
 * many minutes that covers: the steps wholly in it, so the hour a release
 * went live in counts for neither side, or those it touches when it is
 * shorter than one.
 */
export function trafficSeries(
  hours: TrafficPoint[],
  minutes: TrafficPoint[],
  fine: number,
  now: number,
) {
  const points = [
    ...timed(hours).filter((p) => p.t < fine),
    ...timed(minutes).filter((p) => p.t >= fine),
  ];
  const step = (t: number) => (t < fine ? hour : minute);
  return {
    over: (span: Span): Served & { minutes: number } => {
      const [start, end] = covered(span, now, step);
      return {
        ...served(points, [start, end]),
        minutes: (Math.min(end, now) - start) / minute,
      };
    },
  };
}

/** What a service asked other sites over a stretch of time. */
export type Called = Pick<Served, "requests" | "latency"> & {
  /** Answered 403 or 429. */
  refused: number;
  minutes: number;
};

/**
 * A service's outgoing requests up to `now`, in points of `step` ms: `over`
 * adds up a stretch as trafficSeries' does.
 */
export function outgoingSeries(
  points: OutgoingPoint[],
  step: number,
  now: number,
) {
  const all = timed(points);
  return (span: Span): Called => {
    const [start, end] = covered(span, now, () => step);
    const sum: Called = {
      requests: 0,
      refused: 0,
      latency: [],
      minutes: (Math.min(end, now) - start) / minute,
    };
    for (const { point: p } of within(all, [start, end])) {
      sum.requests += p.requests;
      sum.refused += p.refused;
      p.latency?.forEach((n, i) => {
        sum.latency[i] = (sum.latency[i] ?? 0) + n;
      });
    }
    return sum;
  };
}

/** Requests a minute; undefined over less than two minutes. */
export const perMinute = (s: { requests: number; minutes: number }) =>
  s.minutes < 2 ? undefined : s.requests / s.minutes;

/**
 * How often a service called a minute, in `span` before the release that
 * went live at `live`, and since. Only time Dock was counting (from the
 * hour after `countedSince`), in whole points; undefined when either side
 * has none.
 */
export function aroundRelease(
  points: OutgoingPoint[],
  step: number,
  [from, to]: Span,
  live: number,
  countedSince: number,
  now: number,
) {
  const start = Math.max(from, countedSince + hour);
  const whole = (a: number, b: number) =>
    Math.ceil(a / step) < Math.floor(b / step);
  if (!whole(start, live) || !whole(live, to)) return;
  const over = outgoingSeries(points, step, now);
  const before = perMinute(over([start, live]));
  const since = perMinute(over([live, to]));
  return before === undefined || since === undefined
    ? undefined
    : { before, since };
}

/** The share of requests answered 5xx, in percent; undefined without any. */
export const failedShare = (s: Served) =>
  s.requests ? (s.server / s.requests) * 100 : undefined;

/**
 * The time (ms) that a share `q` of requests stayed under, read off the
 * latency buckets the way the server does for its paths: evenly spread
 * within a bucket, and up to twice the last bound past it. Undefined when
 * nothing was measured.
 */
export function quantile(latency: number[], bounds: number[], q: number) {
  const total = latency.reduce((a, b) => a + b, 0);
  if (!total) return undefined;
  const rank = q * total;
  let seen = 0;
  for (const [i, n] of latency.entries()) {
    if (n === 0 || seen + n < rank) {
      seen += n;
      continue;
    }
    const lo = bounds[i - 1] ?? 0;
    const hi = bounds[i] ?? 2 * lo;
    return lo + ((hi - lo) * (rank - seen)) / n;
  }
  return 2 * (bounds.at(-1) ?? 0);
}

/** Cuts [from, to) into stretches of `width`, the last one cut short. */
export const slices = ([from, to]: Span, width: number): Span[] =>
  Array.from(
    { length: Math.max(1, Math.ceil((to - from) / width)) },
    (_, i) => [from + i * width, Math.min(to, from + (i + 1) * width)],
  );

/** The release whose output covers the end of a stretch: the last one live by then. */
export const releaseAt = (releases: Release[], [, to]: Span) =>
  wentLive(releases).find((l) => l.t < to)?.release;

const FAILING = 1;
const ENOUGH = 20;

/**
 * The release a service fails since: over 1% of requests answered 5xx
 * from the moment it went live, still in the last hour, and three times
 * the share of the release before it. Releases after it that failed just
 * as much don't hide it. Undefined while nothing fails, when it failed
 * before too, or with too few requests to say.
 */
export function failingSince(
  points: TrafficPoint[],
  releases: Release[],
  now: number,
) {
  const all = timed(points);
  const recent = failedShare(served(all, [now - hour, now]));
  if (recent === undefined || recent < FAILING) return;
  const live = wentLive(releases);
  let to = Number.POSITIVE_INFINITY;
  let since: (typeof live)[number] | undefined;
  for (const at of live) {
    const own = served(all, [at.t, to]);
    if (own.requests < ENOUGH) return;
    const share = failedShare(own) ?? 0;
    if (share < FAILING || own.server < 5) {
      if (!since) return;
      const after = failedShare(served(all, [since.t, Infinity])) ?? 0;
      if (after < 3 * share) return;
      return {
        release: since.release,
        at: since.t,
        share: after,
        before: { release: at.release, share },
      };
    }
    since = at;
    to = at.t;
  }
}
