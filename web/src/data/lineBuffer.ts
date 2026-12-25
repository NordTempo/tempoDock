import { LOG_CAP } from "./logsPath.ts";

/** The least time between two renders of a log that keeps writing, ms. */
export const FLUSH_EVERY = 250;

/**
 * Lines of one stream waiting for the next render. `push` returns how long
 * to wait before rendering them, ms, or null when a render is already due;
 * `take` empties it for that render, oldest first. A line after a pause
 * renders at once, a busy log every FLUSH_EVERY. A stream younger than
 * that waits only as long as it has run, so a short backlog is there at
 * once. It keeps the newest LOG_CAP lines, and never holds twice that.
 */
export function lineBuffer<T>() {
  let lines: T[] = [];
  let startedAt: number | null = null;
  let takenAt = 0;
  return {
    push(line: T, now: number) {
      startedAt ??= now;
      lines.push(line);
      if (lines.length === 2 * LOG_CAP) lines = lines.slice(-LOG_CAP);
      if (lines.length > 1) return null;
      const wait = Math.min(FLUSH_EVERY, now - startedAt);
      return Math.max(0, takenAt + wait - now);
    },
    take(now: number) {
      const taken = lines;
      lines = [];
      takenAt = now;
      return taken;
    },
  };
}
