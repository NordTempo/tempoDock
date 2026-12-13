import type { BoardProject } from "./boardData";

// Which of the Projects page's projects fold into a line each.

/** How long a deploy keeps a project in a cell. */
const RECENT_MS = 7 * 24 * 3_600_000;

/** Fewest projects before quiet ones fold into lines. */
const QUIET_FROM = 10;

/** Fewest quiet projects worth a section of their own. */
const QUIET_MIN = 4;

/**
 * Splits ranked projects into cells and quiet lines. Quiet means nothing
 * to act on and no deploy in a week; they fold only from 10 projects and
 * when 4 or more would. Cells fill whole rows of `columns`, topped up with
 * the most recently deployed quiet projects, so no cell sits alone.
 */
export function splitQuiet(
  ranked: readonly BoardProject[],
  columns: number,
  now = Date.now(),
): { cells: BoardProject[]; quiet: BoardProject[] } {
  if (ranked.length < QUIET_FROM) return { cells: [...ranked], quiet: [] };
  const busy = (p: BoardProject) => p.rank > 0 || now - p.last <= RECENT_MS;
  const hot = ranked.filter(busy);
  const quiet = ranked.filter((p) => !busy(p));
  if (quiet.length < QUIET_MIN) return { cells: [...ranked], quiet: [] };
  const fill =
    Math.max(columns, Math.ceil(hot.length / columns) * columns) - hot.length;
  return {
    cells: [...hot, ...quiet.slice(0, fill)],
    quiet: quiet.slice(fill),
  };
}
