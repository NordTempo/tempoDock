import { ago, clock, day, plural } from "../../ui/format.ts";
import type { ErrorIssue } from "./data";

/** The text colour of each state. */
export const stateText: Record<ErrorIssue["state"], string> = {
  new: "text-fail",
  regressed: "text-warn-text",
  ongoing: "text-mut",
  resolved: "text-faint",
  ignored: "text-faint",
};

const colors = new RegExp(`${String.fromCharCode(27)}\\[[0-9;]*m`, "g");

/** An error's text without the codes that colour it in a terminal. */
export const plainText = (s: string) => s.replace(colors, "");

const databaseStart =
  /^([A-Z]{3,4} )?\[\d+\] (\S+@\S+ )?(ERROR|FATAL|PANIC): +/;

/**
 * An issue's title as people read it: without the time zone, process
 * number and level a database starts its lines with, or a terminal's
 * colours. The API and `dock errors` keep the title as it was logged.
 */
export const titleOf = (i: ErrorIssue) =>
  i.source === "traffic"
    ? "Requests failing with 5xx"
    : plainText(i.title).replace(databaseStart, "").replace(/^⨯ /, "");

/** An issue's errors in the last 24 hours. */
export const lastDay = (i: ErrorIssue) =>
  (i.trend ?? []).reduce((n, c) => n + c, 0);

/** Whether an issue is open: neither fixed nor hidden. */
export const isOpen = (i: ErrorIssue) =>
  i.state !== "resolved" && i.state !== "ignored";

const hour = 3_600_000;

/** Whether an issue is happening now: seen in the last hour. */
export const isNow = (i: ErrorIssue) =>
  Date.now() - Date.parse(i.last_seen) < hour;

/**
 * Why an open issue needs a look, or "" when it is as usual. One is new
 * for its first day, and back for a day after it came back.
 */
export const reason = (i: ErrorIssue): "spiking" | "back" | "new" | "" =>
  i.spike
    ? "spiking"
    : i.regressed_at && Date.now() - Date.parse(i.regressed_at) < 24 * hour
      ? "back"
      : i.state === "new"
        ? "new"
        : "";

/** The colour of what needs a look and is still happening. */
export const tone = (i: ErrorIssue) =>
  !isOpen(i) || !isNow(i) || !reason(i)
    ? ""
    : reason(i) === "back"
      ? "text-warn-text"
      : "text-fail";

/**
 * A spike's latest full or running hour against the usual rate, "412 in
 * an hour, usually 3"; undefined when it doesn't spike.
 */
export function spikeText(i: ErrorIssue): string | undefined {
  if (!i.spike) return undefined;
  const last = Math.max(0, ...(i.trend ?? []).slice(-2));
  const usual = i.spike.usual < 1 ? "under 1" : Math.round(i.spike.usual);
  return `${last.toLocaleString("en-US")} in an hour, usually ${usual}`;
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

const since = (at: string) =>
  day(at) === day(new Date().toISOString())
    ? clock(at)
    : `${day(at)} ${clock(at)}`;

const times = (n: number) =>
  n === 1 ? "once" : n === 2 ? "twice" : `${n.toLocaleString("en-US")} times`;

const reach: Record<ErrorIssue["source"], string> = {
  frontend: "Visitors hit it in their browser.",
  traffic: "Requests to it failed.",
  logs: "Seen in the logs only.",
};

/**
 * How an issue is doing, as a sentence in two parts: `lead` in the
 * issue's tone ("Happening now"), then the rest (", 38 times since
 * 13:07. Visitors hit it in their browser.").
 */
export function says(i: ErrorIssue): { lead: string; rest: string } {
  if (i.state === "ignored") {
    const by = i.ignored_by ? ` by ${i.ignored_by}` : "";
    const at = i.ignored_at ? ` ${ago(i.ignored_at)}` : "";
    return { lead: "Hidden", rest: ` ${ignoreSpan(i).long},${by}${at}.` };
  }
  if (i.state === "resolved") {
    if (i.ignored_at)
      return {
        lead: "No longer hidden",
        rest: `, last seen ${ago(i.last_seen)}. It comes back if it happens again.`,
      };
    const at = i.resolved_at ? ` ${ago(i.resolved_at)}` : "";
    return i.resolved_by
      ? { lead: "Fixed", rest: `, marked by ${i.resolved_by}${at}.` }
      : { lead: "Closed by itself", rest: `${at}, after a week without it.` };
  }
  const n = lastDay(i);
  if (!isNow(i))
    return {
      lead: "Stopped",
      rest: `, last seen ${ago(i.last_seen)}. ${n ? `Happened ${times(n)} in 24 hours.` : "Nothing in 24 hours."}`,
    };
  const how = ((): { lead: string; rest: string } => {
    if (i.spike)
      return {
        lead: `Spiking since ${since(i.spike.since)}`,
        rest: `: ${spikeText(i)}.`,
      };
    if (reason(i) === "back")
      return {
        lead: "Came back",
        rest: `${i.regressed_at ? ` ${ago(i.regressed_at)}` : ""}, ${times(n)} in 24 hours.`,
      };
    if (i.state === "new")
      return {
        lead: "Happening now",
        rest: `, ${times(i.count)} since ${since(i.first_seen)}.`,
      };
    return {
      lead: "Happening as usual",
      rest: `, ${n >= 24 ? `about ${Math.round(n / 24)} an hour` : `${times(n)} in 24 hours`}.`,
    };
  })();
  return { ...how, rest: `${how.rest} ${reach[i.source]}` };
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
