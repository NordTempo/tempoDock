import { useMemo } from "react";
import { describeCron, knownZone, nextTimes, parseCron } from "./cron";

let zones: string[] | undefined;
const allZones = () => {
  zones ??= [
    "UTC",
    ...Intl.supportedValuesOf("timeZone").filter((z) => z !== "UTC"),
  ];
  return zones;
};

/** The browser's timezone, a new job's default. */
export const localZone = () =>
  Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";

/** A time as "Dec 17 03:00" in tz, with the weekday first if asked. */
export function zoned(at: Date, tz: string, weekday = false) {
  const parts = new Intl.DateTimeFormat("en", {
    timeZone: knownZone(tz) ? tz : "UTC",
    ...(weekday && { weekday: "short" }),
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
  }).formatToParts(at);
  const part = (type: Intl.DateTimeFormatPartTypes) =>
    parts.find((p) => p.type === type)?.value ?? "";
  return [
    weekday && part("weekday"),
    part("month"),
    part("day"),
    `${part("hour")}:${part("minute")}`,
  ]
    .filter(Boolean)
    .join(" ");
}

/** Why a new job's name is refused, or undefined when it is fine or empty. */
export const jobNameError = (name: string) =>
  name && !/^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$/.test(name)
    ? "lower-case letters, digits and dashes, at most 40"
    : undefined;

/**
 * A schedule read back: its words and next three times in tz, or why it
 * is refused; undefined while it is empty.
 */
export function useSchedulePreview(schedule: string, tz: string) {
  return useMemo(() => {
    if (!schedule.trim()) return undefined;
    const parsed = parseCron(schedule);
    if ("error" in parsed) return { error: parsed.error };
    if (!knownZone(tz)) return { error: `unknown timezone ${tz}` };
    return {
      words: describeCron(schedule),
      times: nextTimes(parsed.schedule, tz, Date.now(), 3),
    };
  }, [schedule, tz]);
}

/** A schedule read back by useSchedulePreview. */
export type SchedulePreview = ReturnType<typeof useSchedulePreview>;

/** Whether a read-back schedule can be saved. */
export const scheduleOk = (p: SchedulePreview) => !!p && !("error" in p);

const presets = [
  ["*/15 * * * *", "every 15 minutes"],
  ["0 * * * *", "every hour"],
  ["0 3 * * *", "every day at 03:00"],
  ["0 3 * * 1", "every Monday at 03:00"],
  ["0 3 1 * *", "the 1st of every month"],
] as const;

/**
 * A job's schedule: the common ones by name, cron and timezone inputs, and
 * what they mean (preview, from useSchedulePreview over the same two): its
 * words and next times, or why the schedule is refused.
 */
export function ScheduleFields({
  id,
  schedule,
  timezone,
  onSchedule,
  onTimezone,
  preview,
  readOnly,
}: {
  id: string;
  schedule: string;
  timezone: string;
  onSchedule: (schedule: string) => void;
  onTimezone: (timezone: string) => void;
  preview: SchedulePreview;
  readOnly?: boolean;
}) {
  const tz = timezone.trim() || "UTC";
  const preset = presets.some(([cron]) => cron === schedule);
  return (
    <span className="flex flex-wrap items-center gap-2.5">
      {!readOnly && (
        <select
          aria-label="Common schedules"
          className="field"
          value={preset ? schedule : ""}
          onChange={(e) => e.target.value && onSchedule(e.target.value)}
        >
          <option value="">custom</option>
          {presets.map(([cron, label]) => (
            <option key={cron} value={cron}>
              {label}
            </option>
          ))}
        </select>
      )}
      <input
        id={id}
        aria-label="Schedule"
        placeholder="0 3 * * *"
        spellCheck={false}
        autoComplete="off"
        maxLength={200}
        readOnly={readOnly}
        value={schedule}
        onChange={(e) => onSchedule(e.target.value)}
        className="field w-36 font-mono"
      />
      <input
        aria-label="Timezone"
        list={readOnly ? undefined : `${id}-zones`}
        spellCheck={false}
        autoComplete="off"
        maxLength={64}
        readOnly={readOnly}
        value={timezone}
        onChange={(e) => onTimezone(e.target.value)}
        className="field w-44 font-mono"
      />
      {!readOnly && (
        <datalist id={`${id}-zones`}>
          {allZones().map((z) => (
            <option key={z} value={z} />
          ))}
        </datalist>
      )}
      {preview &&
        ("error" in preview ? (
          <span className="text-fail">{preview.error}</span>
        ) : (
          <>
            {preview.words && (readOnly || !preset) && (
              <span>{preview.words}</span>
            )}
            <span className="text-mut tabular-nums">
              next {preview.times.map((t) => zoned(t, tz, true)).join(" · ")}{" "}
              {tz}
            </span>
          </>
        ))}
    </span>
  );
}
