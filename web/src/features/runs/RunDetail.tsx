import { useQuery } from "@tanstack/react-query";
import type { ServiceRef } from "../../data/types";
import { elapsed } from "../../ui/format";
import { ErrorText } from "../../ui/kit";
import type { State } from "../../ui/status";
import { type CommandRun, isRunning, runQueries } from "./data";

/** A run's timeout when none is given (the API's default), in seconds. */
export const DEFAULT_TIMEOUT = 3600;

/** How long a run or job may take before it is stopped, shortest first. */
export const timeouts = [
  [60, "1m"],
  [300, "5m"],
  [900, "15m"],
  [1800, "30m"],
  [DEFAULT_TIMEOUT, "1h"],
  [7200, "2h"],
  [21_600, "6h"],
  [86_400, "24h"],
] as const;

const shellSafe = /^[\w@%+=:,./-]+$/;

/** The command as one shell word, as `dock run --` sends it. */
export const quote = (command: string) =>
  shellSafe.test(command) ? command : `'${command.replaceAll("'", `'\\''`)}'`;

/** A run's status as the Jobs tab shows it. */
export const runStates: Record<CommandRun["status"], State> = {
  running: { tone: "prog", glyph: "◐", label: "running" },
  succeeded: { tone: "ok", glyph: "●", label: "succeeded" },
  failed: { tone: "fail", glyph: "✕", label: "failed" },
  timed_out: { tone: "fail", glyph: "✕", label: "timed out" },
  canceled: { tone: "mut", glyph: "○", label: "canceled" },
  interrupted: { tone: "mut", glyph: "○", label: "interrupted" },
  skipped: { tone: "mut", glyph: "–", label: "skipped" },
};

/** A run's status, a failure naming its exit code. */
export const runState = (r: Pick<CommandRun, "status" | "exit_code">) =>
  r.status === "failed" && r.exit_code
    ? { ...runStates.failed, label: `exit ${r.exit_code}` }
    : runStates[r.status];

/** How long a run took, once it ended. */
export const took = (r: CommandRun) =>
  r.finished_at
    ? elapsed(Date.parse(r.finished_at) - Date.parse(r.started_at))
    : "";

/**
 * An opened run: its release, volumes and limit, why it failed or was
 * skipped, and its output once it ended (scope deploy).
 */
export function RunDetail({
  serviceRef: ref,
  run: r,
  canRead,
}: {
  serviceRef: ServiceRef;
  run: CommandRun;
  canRead: boolean;
}) {
  const ended = !isRunning(r);
  const skipped = r.status === "skipped";
  const full = useQuery({
    ...runQueries.one(ref, r.id),
    enabled: ended && canRead && !skipped,
  });
  return (
    <div className="flex flex-col gap-2">
      {!skipped && (
        <p className="text-mut">
          <span className="font-mono">r{r.release}</span>
          {r.job ? "" : ` · volumes ${r.volumes}`} · stops after{" "}
          {elapsed(r.timeout_seconds * 1000)}
          {r.tty && " · terminal"}
          {r.snapshot ? ` · snapshot ${r.snapshot} taken before` : ""}
        </p>
      )}
      {r.command.includes("\n") && (
        <pre className="max-h-40 overflow-auto font-mono text-xs whitespace-pre-wrap text-sec">
          {r.command}
        </pre>
      )}
      {r.error && (
        <p className={skipped ? "text-mut" : "text-fail"}>{r.error}</p>
      )}
      {r.cause && (
        // The deploy diagnosis's rules over its exit and output (ADR 0071).
        <p>
          <span className="text-mut">Likely cause:</span> {r.cause}
        </p>
      )}
      {skipped ? null : !ended ? (
        <p className="text-mut">Output appears when it ends.</p>
      ) : !canRead ? (
        <p className="text-mut">Reading output needs deploy access.</p>
      ) : full.error ? (
        <ErrorText error={full.error} />
      ) : !full.data ? (
        <p className="text-mut">Loading output.</p>
      ) : full.data.output ? (
        <Output text={full.data.output} />
      ) : (
        <p className="text-mut">
          {r.tty ? "Terminal sessions keep no output." : "No output."}
        </p>
      )}
    </div>
  );
}

const scrollToEnd = (el: HTMLElement | null) => {
  if (el) el.scrollTop = el.scrollHeight;
};

/** A run's output tail, scrolled to its end: the last lines matter most. */
export function Output({ text }: { text: string }) {
  return (
    <pre
      ref={scrollToEnd}
      className="max-h-96 overflow-auto rounded-ctl border border-line bg-side px-3 py-2.5 font-mono text-xs whitespace-pre-wrap wrap-anywhere text-sec"
    >
      {text}
    </pre>
  );
}
