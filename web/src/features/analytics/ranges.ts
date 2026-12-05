import type { CustomRange, PickedRange, StatsRange } from "./loaders";

// Ranges for the date picker: what the URL keeps (PickedRange) resolves
// to what views query (StatsRange), calendar ranges in the browser's own
// time zone, and those to the API's range or from and to.

const DAY = 86_400_000;

/** Midnight starting t's day, in the browser's time zone. */
export const dayStart = (t: number) => new Date(t).setHours(0, 0, 0, 0);

/** Midnight starting the day n days after t's (before, for a negative n):
 * by the calendar, as a day around a clock change isn't 24 hours. */
export const dayAfter = (t: number, n: number) => {
  const d = new Date(t);
  return new Date(d.getFullYear(), d.getMonth(), d.getDate() + n).getTime();
};

/** Midnight starting the day after t's. */
export const nextDay = (t: number) => dayAfter(t, 1);

/** A range of its own: from..to, or from.. to run until now. */
export const custom = (from: number, to?: number): CustomRange =>
  to === undefined ? `${from}..` : `${from}..${to}`;

/**
 * The range a picked one queries. Calendar ranges start at a midnight
 * here and run until now, or end at one; all starts on the site's
 * first day.
 */
export function resolveRange(r: PickedRange, created: string): StatsRange {
  const now = new Date();
  const y = now.getFullYear();
  const m = now.getMonth();
  const today = dayStart(now.getTime());
  switch (r) {
    case "today":
      return custom(today);
    case "yesterday":
      return custom(dayAfter(today, -1), today);
    case "month":
      return custom(new Date(y, m, 1).getTime());
    case "lastmonth":
      return custom(
        new Date(y, m - 1, 1).getTime(),
        new Date(y, m, 1).getTime(),
      );
    case "year":
      return custom(new Date(y, 0, 1).getTime());
    case "all":
      // A site not found yet: its last year.
      return created ? custom(dayStart(Date.parse(created))) : "12m";
    default:
      return r;
  }
}

/** A range's from and to, to being now for one that runs until now. */
export function bounds(r: StatsRange): [number, number] {
  const now = Date.now();
  const named: Record<string, number> = {
    "24h": DAY,
    "7d": 7 * DAY,
    "30d": 30 * DAY,
    "90d": 90 * DAY,
    "12m": 365 * DAY,
  };
  const span = named[r];
  if (span !== undefined) return [now - span, now];
  const [from = "0", to = ""] = r.split("..");
  return [Number(from), to ? Number(to) : now];
}

/** The API's parameters for a range: its name, or from and to. */
export function rangeQuery(r: StatsRange): {
  range?: "24h" | "7d" | "30d" | "90d" | "12m";
  from?: number;
  to?: number;
} {
  if (!r.includes("..")) return { range: r as "24h" };
  const [from, to] = bounds(r);
  return { from, to };
}

/** "30 days", "24 hours": a range's length, for "vs the previous …". */
export function length(r: StatsRange) {
  const [from, to] = bounds(r);
  const h = Math.round((to - from) / 3_600_000);
  if (h <= 48) return h === 24 ? "day" : `${h} hours`;
  const d = Math.round(h / 24);
  return `${d} days`;
}
