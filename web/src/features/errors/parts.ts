import { clock, day, plural } from "../../ui/format";
import type { ErrorIssue } from "./data";

/** The text colour of each state. */
export const stateText: Record<ErrorIssue["state"], string> = {
  new: "text-fail",
  regressed: "text-warn-text",
  ongoing: "text-mut",
  resolved: "text-faint",
  ignored: "text-faint",
};

/** An issue's errors in the last 24 hours. */
export const lastDay = (i: ErrorIssue) =>
  (i.trend ?? []).reduce((n, c) => n + c, 0);

/**
 * A spiking issue's last hour against its usual rate, "412 last hour,
 * usually 3"; undefined when it doesn't spike.
 */
export function spikeText(i: ErrorIssue): string | undefined {
  if (!i.spike) return undefined;
  const trend = i.trend ?? [];
  const last = Math.max(0, ...trend.slice(-2));
  const usual = i.spike.usual < 1 ? "under 1" : Math.round(i.spike.usual);
  return `${last} last hour, usually ${usual}`;
}

/**
 * How long an ignored issue stays ignored, short for a list's state
 * column ("to a spike", "to Dec 25", "100 more") and long for its page
 * ("until it spikes", "until Dec 25 09:00", "for 100 more errors").
 */
export function ignoreSpan(i: ErrorIssue): { short: string; long: string } {
  if (i.ignored_until_spike)
    return { short: "to a spike", long: "until it spikes" };
  if (i.ignored_until)
    return {
      short: `to ${day(i.ignored_until)}`,
      long: `until ${day(i.ignored_until)} ${clock(i.ignored_until)}`,
    };
  if (i.ignored_until_count) {
    const more = Math.max(i.ignored_until_count - i.count, 0);
    return { short: `${more} more`, long: `for ${plural(more, "more error")}` };
  }
  return { short: "", long: "for good" };
}

/**
 * Whether an issue may have happened in a stretch of time (ms): seen
 * first before its end and last after its start.
 */
export const seenIn = (
  i: ErrorIssue,
  span: readonly [from: number, to: number] | undefined,
) =>
  !span ||
  (Date.parse(i.first_seen) < span[1] && Date.parse(i.last_seen) >= span[0]);
