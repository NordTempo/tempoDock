import type { Release } from "../api/schema.ts";
import type { Palette } from "./summary.ts";

/** A release someone watches on the lock screen. */
export type Watch = {
  /** The account's key (accounts.ts). */
  account: string;
  project: string;
  environment: string;
  service: string;
  release: number;
};

/** Where a watched release is: still going, or done one way or another. */
export type Phase = "running" | "live" | "failed" | "stopped";

/**
 * The Live Activity's (iOS) or progress notification's (Android) content,
 * ready to lay out: the native runtime can't import code, so every word
 * and colour is decided here.
 */
export type DeployCard = {
  /** "web release 33" */
  title: string;
  /** "homepage · production" */
  where: string;
  phase: Phase;
  /** "building", "health checking", "is live", "failed". */
  status: string;
  statusColor: string;
  /** Build, Deploy, Health, Live: the colour of each step's bar and name. */
  bars: string[];
  names: string[];
  /** The step the release is at, 0 to 3, kept so a failure marks it. */
  step: number;
  /** Lines under the steps once it is done. */
  lines: string[];
  /** When the release started, in ms, for the iPhone's ticking timer. */
  started: number;
  /** "3:05": the time since it started, or how long it took once done. */
  elapsed: string;
  /** The release that served when watching began. */
  serving?: number;
  /** The app's colours, for the layout's fixed text and background. */
  ink: Palette;
};

type Seen = Pick<
  Release,
  "number" | "status" | "created_at" | "finished_at" | "error"
>;

const at: Record<Seen["status"], number | undefined> = {
  queued: 0,
  building: 0,
  starting: 1,
  health_checking: 2,
  active: undefined,
  failed: undefined,
  superseded: undefined,
  canceled: undefined,
};

const said: Record<Seen["status"], string> = {
  queued: "queued",
  building: "building",
  starting: "deploying",
  health_checking: "health checking",
  active: "is live",
  failed: "failed",
  superseded: "was replaced by a newer release",
  canceled: "was canceled",
};

/**
 * The card for a watched release from the service's newest releases and
 * the card before it. A release missing from the list was pushed out by
 * newer ones, so it shows as stopped.
 */
export function deployCard(
  watch: Watch,
  releases: readonly Seen[],
  before: DeployCard | undefined,
  palette: Palette,
  now: number,
): DeployCard {
  const release = releases.find((r) => r.number === watch.release);
  const serving =
    before?.serving ??
    releases.find((r) => r.status === "active" && r.number !== watch.release)
      ?.number;
  const status = release?.status ?? "superseded";
  const phase: Phase =
    status === "active"
      ? "live"
      : status === "failed"
        ? "failed"
        : at[status] === undefined
          ? "stopped"
          : "running";
  const step = phase === "live" ? 3 : (at[status] ?? before?.step ?? 0);
  const started = release
    ? Date.parse(release.created_at)
    : (before?.started ?? now);
  const ended =
    phase === "running"
      ? now
      : release?.finished_at
        ? Date.parse(release.finished_at)
        : now;
  const elapsed = clock(ended - started);

  const current =
    phase === "failed"
      ? palette.fail
      : phase === "stopped"
        ? palette.off
        : palette.warn;
  const bars = [0, 1, 2, 3].map((i) =>
    phase === "live" || i < step
      ? palette.ok
      : i === step
        ? current
        : palette.track,
  );
  const names = [0, 1, 2, 3].map((i) =>
    phase === "live" || i < step
      ? palette.ok
      : i === step && phase === "running"
        ? palette.fg
        : palette.off,
  );

  const lines: string[] = [];
  if (phase === "live") {
    lines.push(
      serving
        ? `Live in ${elapsed}, replaced release ${serving}`
        : `Live in ${elapsed}`,
    );
  }
  if (phase === "failed") {
    const why = release?.error?.split("\n")[0]?.trim();
    if (why) lines.push(why.length > 80 ? `${why.slice(0, 79)}…` : why);
    if (serving) lines.push(`Release ${serving} still serves`);
  }

  return {
    title: `${watch.service} release ${watch.release}`,
    where: `${watch.project} · ${watch.environment}`,
    phase,
    status: said[status],
    statusColor:
      phase === "live"
        ? palette.ok
        : phase === "failed"
          ? palette.fail
          : phase === "stopped"
            ? palette.off
            : palette.fg,
    bars,
    names,
    step,
    lines,
    started,
    elapsed,
    serving,
    ink: palette,
  };
}

/** "0:42", "3:05", "1:02:09". */
export function clock(ms: number) {
  const total = Math.max(0, Math.floor(ms / 1000));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = String(total % 60).padStart(2, "0");
  return h ? `${h}:${String(m).padStart(2, "0")}:${s}` : `${m}:${s}`;
}
