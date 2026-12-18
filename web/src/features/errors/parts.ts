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
