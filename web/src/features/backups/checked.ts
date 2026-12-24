import type { components } from "../../api/schema";
import type { State } from "../../ui/status";

// Checked backups (ADR 0096) in words: a repository's weekly check and a

type Check = components["schemas"]["BackupCheck"];

/** How times read: "3d ago" and "Sunday 03:00". */
export type Words = {
  ago: (iso: string) => string;
  at: (iso: string) => string;
};

/**
 * One part of the line: its state, when it runs next, and the command
 * that says more.
 */
export type CheckedPart = State & { key: string; next?: string; hint?: string };

type Checked = {
  check?: Check;
  drill?: Check;
  next_check_at?: string;
  next_drill_at?: string;
};

const ended = (c: Check) => c.finished_at ?? c.started_at;
const reason = (text: string | undefined) => (text ? `: ${text}` : "");

const planned = (c: Check, at: string | undefined, words: Words) =>
  at && `${c.status === "failed" ? "runs again" : "next"} ${words.at(at)}`;

function checkPart(c: Check, { ago }: Words): CheckedPart {
  const key = "check";
  switch (c.status) {
    case "running":
      return { key, tone: "prog", glyph: "◐", label: "Checking now" };
    case "succeeded":
      return { key, tone: "ok", glyph: "●", label: `Checked ${ago(ended(c))}` };
    case "failed":
      return {
        key,
        tone: "fail",
        glyph: "✕",
        label: `Check failed ${ago(ended(c))}${reason(c.error)}`,
        hint: "dock backup check",
      };
    case "skipped":
      return {
        key,
        tone: "warn",
        glyph: "▲",
        label: `Check skipped${reason(c.detail)}`,
      };
  }
}

function drillPart(d: Check, { ago }: Words): CheckedPart {
  const key = "drill";
  switch (d.status) {
    case "running":
      return { key, tone: "prog", glyph: "◐", label: "Restore drill running" };
    case "succeeded":
      return {
        key,
        tone: "ok",
        glyph: "●",
        label: `Restore drill passed ${ago(ended(d))}${d.detail ? `, ${d.detail}` : ""}`,
      };
    case "failed":
      return {
        key,
        tone: "fail",
        glyph: "✕",
        label: `Restore drill failed ${ago(ended(d))}${reason(d.error)}`,
      };
    case "skipped":
      return {
        key,
        tone: "warn",
        glyph: "▲",
        label: `Restore drill skipped${reason(d.detail)}`,
      };
  }
}

/**
 * The parts of a service's status line, in order: the repository's check,
 * then the restore drill, each with when it runs next, or when it first
 * will. With results but nothing planned it ends by saying the weekly
 * checks are off. Empty when there is nothing to say.
 */
export function checkedParts(
  { check, drill, next_check_at, next_drill_at }: Checked,
  words: Words,
): CheckedPart[] {
  const parts: CheckedPart[] = [];
  if (check)
    parts.push({
      ...checkPart(check, words),
      next: planned(check, next_check_at, words),
    });
  else if (next_check_at)
    parts.push({
      key: "check",
      tone: "mut",
      label: `First check ${words.at(next_check_at)}`,
    });
  if (drill)
    parts.push({
      ...drillPart(drill, words),
      next: planned(drill, next_drill_at, words),
    });
  else if (next_drill_at)
    parts.push({
      key: "drill",
      tone: "mut",
      label: `First restore drill ${words.at(next_drill_at)}`,
    });
  if (parts.length && !next_check_at && check?.status !== "running")
    parts.push({ key: "off", tone: "mut", label: "Weekly checks are off" });
  return parts;
}

/**
 * A repository's cell on the console's Backups page: "3d ago", "failed 3d
 * ago" (the error goes under it), "running", or when its first check runs.
 * Undefined when it was never checked and the weekly checks are off.
 */
export function repositoryChecked(
  check: Check | undefined,
  next: string | undefined,
  { ago, at }: Words,
): State | undefined {
  if (!check)
    return next ? { tone: "mut", label: `first check ${at(next)}` } : undefined;
  switch (check.status) {
    case "running":
      return { tone: "prog", glyph: "◐", label: "running" };
    case "succeeded":
      return { tone: "ok", glyph: "●", label: ago(ended(check)) };
    case "failed":
      return {
        tone: "fail",
        glyph: "✕",
        label: `failed ${ago(ended(check))}`,
      };
    case "skipped":
      return { tone: "warn", glyph: "▲", label: "skipped" };
  }
}

/**
 * The latest check of a repositories row. Local repositories are one per
 * server; a bucket's check ran on the control plane's server, so a bucket
 * matches by repository alone.
 */
export const checkOf = (
  checks: readonly Check[],
  row: { repository: string; server?: string },
) =>
  checks.find(
    (c) =>
      c.repository === row.repository &&
      (row.repository !== "local" || c.server === row.server),
  );
