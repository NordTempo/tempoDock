import { useState } from "react";
import type { components } from "../../api/schema";
import { clock, day, elapsed } from "../../ui/format";
import { Act, Button, Check, ErrorText } from "../../ui/kit";
import { Saved } from "../create/form";
import { type DownSettings, downFlags, downOf } from "./data";

// When an uptime check counts as down (ADR 0055, "Confirmed downtime"):

type Schema = components["schemas"];
type UptimeCheck = Schema["UptimeCheck"];
type Patch = Schema["UpdateUptimeCheckRequest"];

const label = "flex flex-col gap-1";
const control = "h-[34px]";

/**
 * The fields, controlled. `confirm` says where a failing probe is
 * repeated from, or why it can't be (an existing check's
 * confirm_from / confirm_unavailable); unknown for a new check.
 */
export function DownFields({
  value: v,
  onChange,
  confirm,
}: {
  value: DownSettings;
  onChange: (v: DownSettings) => void;
  confirm?: { from?: string; unavailable?: string };
}) {
  const set = (patch: Partial<DownSettings>) => onChange({ ...v, ...patch });
  const slow = v.slow_ms > 0;
  return (
    <span className="flex flex-wrap items-end gap-2.5">
      <label className={label}>
        <span className="text-xs text-sec">Failures before down</span>
        <input
          type="number"
          min={1}
          max={10}
          value={v.failures_before_down}
          onChange={(e) =>
            set({ failures_before_down: Number(e.target.value) })
          }
          className={`field w-[96px] font-mono ${control}`}
        />
      </label>
      <label className={label} title="How soon a failed probe is repeated">
        <span className="text-xs text-sec">Retry after, seconds</span>
        <input
          type="number"
          min={10}
          max={60}
          value={v.retry_seconds}
          onChange={(e) => set({ retry_seconds: Number(e.target.value) })}
          className={`field w-[96px] font-mono ${control}`}
        />
      </label>
      <label className={label}>
        <span className="text-xs text-sec">Timeout, seconds</span>
        <input
          type="number"
          min={1}
          max={30}
          value={v.timeout_seconds}
          onChange={(e) => set({ timeout_seconds: Number(e.target.value) })}
          className={`field w-[96px] font-mono ${control}`}
        />
      </label>
      <label className={label} title="An answer past the timeout always fails">
        <span className="text-xs text-sec">Slow counts as</span>
        <select
          value={slow ? "failure" : "ok"}
          onChange={(e) =>
            set({
              slow_ms:
                e.target.value === "failure"
                  ? Math.min(2000, v.timeout_seconds * 1000 - 1)
                  : 0,
            })
          }
          className={`field min-w-[96px] ${control}`}
        >
          <option value="ok">ok</option>
          <option value="failure">failure</option>
        </select>
      </label>
      {slow && (
        <label className={label}>
          <span className="text-xs text-sec">Slower than, ms</span>
          <input
            type="number"
            min={1}
            max={v.timeout_seconds * 1000 - 1}
            value={v.slow_ms}
            onChange={(e) => set({ slow_ms: Number(e.target.value) })}
            className={`field w-[96px] font-mono ${control}`}
          />
        </label>
      )}
      <span className={`${label} ${control} justify-center`}>
        <Check
          label={
            confirm?.from
              ? `Confirm from another server (${confirm.from})`
              : "Confirm from another server"
          }
          checked={v.confirm_elsewhere && !confirm?.unavailable}
          disabled={!!confirm?.unavailable}
          reason={
            confirm?.unavailable && `Unavailable: ${confirm.unavailable}.`
          }
          title="Before down, repeat the failing probe from a second server; if it passes, the prober's side failed and nothing counts"
          onChange={(c) => set({ confirm_elsewhere: c })}
        />
      </span>
    </span>
  );
}

/**
 * A check's form, in place under its row: when it counts as down, and with
 * `intervals` also how often it runs and what counts as up, saved together
 * and at once. Only what changed is sent. `onRemove` adds Remove check.
 */
export function AdvancedEdit({
  check: c,
  intervals,
  update,
  cli,
  onClose,
  onRemove,
}: {
  check: UptimeCheck;
  update: {
    mutate: (v: { id: number } & Patch, o?: { onSuccess?: () => void }) => void;
    isPending: boolean;
    isSuccess: boolean;
    error: Error | null;
  };
  /** `dock uptime update <id>` with the check's target flags. */
  cli: string;
  onClose: () => void;
  onRemove?: () => void;
  intervals?: readonly (readonly [seconds: number, label: string])[];
}) {
  const [every, setEvery] = useState(c.interval_seconds);
  const [status, setStatus] = useState(c.expect_status);
  const [saved, setSaved] = useState(() => downOf(c));
  const [draft, setDraft] = useState(saved);
  const flags = downFlags(draft, saved);
  const patch: Patch = {};
  if (every !== c.interval_seconds) {
    patch.interval_seconds = every;
    flags.unshift(`--interval ${every}s`);
  }
  if (status !== c.expect_status) {
    patch.expect_status = status;
    flags.unshift(`--status ${status}`);
  }
  if (draft.timeout_seconds !== saved.timeout_seconds)
    patch.timeout_seconds = draft.timeout_seconds;
  if (draft.failures_before_down !== saved.failures_before_down)
    patch.failures_before_down = draft.failures_before_down;
  if (draft.retry_seconds !== saved.retry_seconds)
    patch.retry_seconds = draft.retry_seconds;
  if (draft.slow_ms !== saved.slow_ms) patch.slow_ms = draft.slow_ms;
  if (draft.confirm_elsewhere !== saved.confirm_elsewhere)
    patch.confirm_elsewhere = draft.confirm_elsewhere;
  return (
    <form
      aria-label={`Advanced settings of ${c.url}`}
      className="flex max-w-[760px] flex-col gap-3 py-1"
      onKeyDown={(e) => e.key === "Escape" && onClose()}
      onSubmit={(e) => {
        e.preventDefault();
        if (flags.length)
          update.mutate(
            { id: c.id, ...patch },
            { onSuccess: () => setSaved(draft) },
          );
      }}
    >
      {intervals && (
        <span className="flex flex-wrap items-end gap-2.5">
          <label className={label}>
            <span className="text-xs text-sec">Every</span>
            <select
              value={every}
              onChange={(e) => setEvery(Number(e.target.value))}
              className={`field min-w-[96px] ${control}`}
            >
              {!intervals.some(([s]) => s === c.interval_seconds) && (
                <option value={c.interval_seconds}>
                  {c.interval_seconds}s
                </option>
              )}
              {intervals.map(([s, name]) => (
                <option key={s} value={s}>
                  {name}
                </option>
              ))}
            </select>
          </label>
          <label className={label}>
            <span className="text-xs text-sec">Up when it answers</span>
            <input
              value={status}
              onChange={(e) => setStatus(e.target.value.trim())}
              list="uptime-statuses"
              className={`field w-[120px] font-mono ${control}`}
            />
          </label>
        </span>
      )}
      <DownFields
        value={draft}
        onChange={setDraft}
        confirm={{ from: c.confirm_from, unavailable: c.confirm_unavailable }}
      />
      <span className="text-mut">
        Down after {c.failures_before_down} failed probes in a row,{" "}
        {c.retry_seconds} s apart
        {c.confirm_from
          ? `, confirmed from ${c.confirm_from}`
          : c.confirm_unavailable
            ? ", from one server only"
            : ", not confirmed elsewhere"}
        . Fewer failures are a blip: in the history, never in uptime or on
        status pages.
      </span>
      <span className="flex flex-wrap items-center gap-2">
        <Act
          small
          primary
          type="submit"
          cli={`${cli} ${flags.join(" ") || "--failures <n>"}`}
          disabled={!flags.length || !status || update.isPending}
        >
          Save
        </Act>
        <Button small onClick={onClose}>
          Close
        </Button>
        <Saved ok={update.isSuccess} />
        <span className="text-xs text-mut">Applies at once.</span>
        <ErrorText error={update.error} />
        {onRemove && (
          <Button small danger className="ml-auto" onClick={onRemove}>
            Remove check…
          </Button>
        )}
      </span>
    </form>
  );
}

type Row = {
  key: string;
  at: string;
  url: string;
  what: string;
  span: string;
  tone: "fail" | "warn" | "mut";
  detail?: string;
};

/**
 * A check's or checks' history, newest first: downs (from the first
 * failure until it answered again), blips and probe problems, the latter
 * labelled as not counted.
 */
export function CheckHistory({
  checks,
  limit = 8,
}: {
  checks: Pick<UptimeCheck, "url" | "history">[];
  limit?: number;
}) {
  const rows: Row[] = checks.flatMap((c) =>
    (c.history ?? []).map((e): Row => {
      const span = e.ended_at
        ? elapsed(Date.parse(e.ended_at) - Date.parse(e.started_at))
        : "ongoing";
      const times = e.count > 1 ? ` ×${e.count}` : "";
      const err = e.error ? `${e.error}. ` : "";
      const base = {
        key: `${c.url}${e.started_at}${e.kind}`,
        at: e.started_at,
        url: c.url,
        span,
      };
      switch (e.kind) {
        case "down":
          return { ...base, what: "down", tone: "fail", detail: e.error };
        case "blip":
          return {
            ...base,
            what: `blip${times}`,
            tone: "warn",
            detail: `${err}Not counted: it answered before it was down.`,
          };
        default:
          return {
            ...base,
            what: `probe problem on ${e.server}${times}`,
            tone: "mut",
            detail: `${err}${e.other ?? "Another server"} reached it, so it was the prober's side. Not counted.`,
          };
      }
    }),
  );
  rows.sort((a, b) => b.at.localeCompare(a.at));
  if (rows.length === 0) return null;
  const many = new Set(checks.map((c) => c.url)).size > 1;
  return (
    <div className="flex flex-col gap-1">
      <h3 className="font-semibold">Downtime and blips</h3>
      <ul className="flex flex-col gap-1 tabular-nums">
        {rows.slice(0, limit).map((r) => (
          <li
            key={r.key}
            className="flex flex-wrap gap-x-3 text-mut sm:grid sm:grid-cols-[110px_130px_80px_minmax(0,1fr)]"
            title={r.detail}
          >
            <span className="text-fg">
              {day(r.at)} {clock(r.at)}
            </span>
            <span
              className={
                r.tone === "fail"
                  ? "text-fail"
                  : r.tone === "warn"
                    ? "text-warn-text"
                    : "text-sec"
              }
            >
              {r.what}
            </span>
            <span>{r.span}</span>
            <span className="min-w-0 basis-full sm:truncate">
              {many && <span className="font-mono">{r.url} </span>}
              {r.detail}
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}
