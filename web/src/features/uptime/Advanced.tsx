import { useState } from "react";
import type { components } from "../../api/schema";
import { clock, day, elapsed } from "../../ui/format";
import { Act, Button, Check, ErrorText } from "../../ui/kit";
import { Saved } from "../create/form";
import { type DownSettings, downFlags } from "./data";

// When an uptime check counts as down (ADR 0055, "Confirmed downtime"):
// its Advanced settings, for a service's checks and outside checks alike,
// and its history of incidents, blips and probe problems.

type Schema = components["schemas"];
type UptimeCheck = Schema["UptimeCheck"];
type Patch = Schema["UpdateUptimeCheckRequest"];

/** A check's current settings. */
const downOf = (c: UptimeCheck): DownSettings => ({
  timeout_seconds: c.timeout_seconds,
  failures_before_down: c.failures_before_down,
  retry_seconds: c.retry_seconds,
  slow_ms: c.slow_ms,
  confirm_elsewhere: c.confirm_elsewhere,
});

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
 * A check's Advanced section, in place under its row: the fields, saved
 * together. Only what changed is sent.
 */
export function AdvancedEdit({
  check: c,
  update,
  cli,
  onClose,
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
}) {
  const saved = downOf(c);
  const [draft, setDraft] = useState(saved);
  const flags = downFlags(draft, saved);
  const patch: Patch = {};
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
      className="flex max-w-[760px] flex-col gap-2 py-1"
      onKeyDown={(e) => e.key === "Escape" && onClose()}
      onSubmit={(e) => {
        e.preventDefault();
        if (flags.length) update.mutate({ id: c.id, ...patch });
      }}
    >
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
      <DownFields
        value={draft}
        onChange={setDraft}
        confirm={{ from: c.confirm_from, unavailable: c.confirm_unavailable }}
      />
      <span className="flex flex-wrap items-center gap-2">
        <Act
          small
          primary
          type="submit"
          cli={`${cli} ${flags.join(" ") || "--failures <n>"}`}
          disabled={!flags.length || update.isPending}
        >
          Save
        </Act>
        <Button small onClick={onClose}>
          Close
        </Button>
        <Saved ok={update.isSuccess} />
        <ErrorText error={update.error} />
      </span>
    </form>
  );
}

type Row = {
  key: string;
  at: string;
  url: string;
  what: string;
  /** How long, or "ongoing" for an incident still open. */
  span: string;
  tone: "fail" | "warn" | "mut";
  detail?: string;
};

/**
 * A check's or checks' history, newest first: incidents (confirmed
 * downs), blips and probe problems, the latter labelled as not counted.
 */
export function CheckHistory({
  checks,
  limit = 8,
}: {
  checks: Pick<UptimeCheck, "url" | "incidents" | "history">[];
  limit?: number;
}) {
  const rows: Row[] = checks.flatMap((c) => [
    ...(c.incidents ?? []).map(
      (i): Row => ({
        key: `i${i.alert_id}`,
        at: i.opened_at,
        url: c.url,
        what: "down",
        span: i.resolved_at
          ? elapsed(Date.parse(i.resolved_at) - Date.parse(i.opened_at))
          : "ongoing",
        tone: "fail",
        detail: i.message,
      }),
    ),
    ...(c.history ?? []).map(
      (e): Row => ({
        key: `e${c.url}${e.started_at}${e.kind}`,
        at: e.started_at,
        url: c.url,
        what:
          e.kind === "blip"
            ? `blip${e.count > 1 ? ` ×${e.count}` : ""}`
            : `probe problem on ${e.server}${e.count > 1 ? ` ×${e.count}` : ""}`,
        span: elapsed(Date.parse(e.ended_at) - Date.parse(e.started_at)),
        tone: e.kind === "blip" ? "warn" : "mut",
        detail:
          e.kind === "blip"
            ? `${e.error ? `${e.error}. ` : ""}Not counted: it answered before it was down.`
            : `${e.error ? `${e.error}. ` : ""}${e.other ?? "Another server"} reached it, so it was the prober's side. Not counted.`,
      }),
    ),
  ]);
  rows.sort((a, b) => b.at.localeCompare(a.at));
  if (rows.length === 0) return null;
  const many = new Set(checks.map((c) => c.url)).size > 1;
  return (
    <div className="flex flex-col gap-1">
      <h3 className="font-semibold">History</h3>
      <ul className="flex flex-col gap-1">
        {rows.slice(0, limit).map((r) => (
          <li
            key={r.key}
            className="flex flex-wrap gap-x-3 text-mut"
            title={r.detail}
          >
            <span className="font-mono text-fg">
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
            {many && <span className="font-mono">{r.url}</span>}
            <span className="min-w-0 flex-1 truncate">{r.detail}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}
