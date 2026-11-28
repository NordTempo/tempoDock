// Which deploy step a failed or canceled release ended on. Pure, so
// `pnpm check:unit` tests it (failedStep.unit.test.ts).

import type { Release } from "../../data/types.ts";

/**
 * What places a release's end on a step: its stored failure, and which
 * progress events it reached. `built` means the image is ready on the
 * release's server: built there, or built elsewhere and pulled since.
 */
export type Ended = Pick<Release, "error" | "error_code"> & {
  built: boolean;
  started: boolean;
  healthy: boolean;
};

// Errors of the start step that come before a container runs: its
// network, volumes, stopping the old container of a stateful service,
// the pre-deploy command (and its snapshot), and the container itself.
const startErrors =
  /^(start container|create network|create volume|stop release|pre-deploy|snapshot of)/i;

/**
 * The index of the step (0 build, 1 start, 2 health check, 3 traffic
 * moved) a release ended on. The stored failure (code, else the error's
 * own words) decides over progress events, so this page and the deploy
 * window name the same cause; without either, the last event reached.
 */
export function endedStep(r: Ended): number {
  const error = r.error ?? "";
  if (r.error_code === "build_failed" || /^(build|pull)/i.test(error)) return 0;
  if (r.error_code === "health_check_failed" || /^health check/i.test(error))
    return 2;
  if (startErrors.test(error)) return 1;
  if (!r.started) return r.built ? 1 : 0;
  return r.healthy ? 3 : 2;
}
