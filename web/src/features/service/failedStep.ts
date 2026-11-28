// Which deploy step a failed or canceled release ended on. Pure, so
// `pnpm check:unit` tests it (failedStep.unit.test.ts).

/** The fields of a release that place its end on a step. */
export type Ended = {
  error?: string | null;
  error_code?: string | null;
  /** Progress events seen: "Built …", "Started container …", "Health check passed". */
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
