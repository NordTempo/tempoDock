import { isFailing } from "../../data/problems";
import type { ProjectOverview, ServiceView } from "../../data/types";
import type { Alert } from "../alerts/data";
import { stages, step } from "./pipeline";

// The Projects page as a board: a cell per project, worst first (the
// quiet ones fold into lines, ./quiet.ts).

/** Promotable services between two environments, for a cell's Promote. */
export type Ahead = { from: string; to: string; services: string[] };

/** A project with what its cell shows, ranked for the board's order. */
export type BoardProject = {
  overview: ProjectOverview;
  /** The environment its cell lists: production, else the last lane. */
  services: ServiceView[];
  alerts: Alert[];
  ahead: Ahead | undefined;
  staged: { environment: string; count: number } | undefined;
  deploying: boolean;
  /** Newest release's time, in ms; 0 for a project never deployed. */
  last: number;
  /** 4 critical or failing, 3 deploying, 2 warning, 1 promote or staged. */
  rank: number;
};

/** A project's cell data from its overview and the org's open alerts. */
export function boardProject(
  overview: ProjectOverview,
  alerts: Alert[],
): BoardProject {
  const { lanes } = stages(overview.environments);
  const all = overview.environments.flatMap((e) => e.services);
  const services = lanes.at(-1)?.services ?? [];
  let ahead: Ahead | undefined;
  for (const [i, lane] of lanes.entries()) {
    const before = lanes[i - 1];
    if (!before) continue;
    const names = lane.services
      .filter(
        (s) =>
          step(
            before.services.find((b) => b.service.name === s.service.name),
            s,
          )?.kind === "ahead",
      )
      .map((s) => s.service.name);
    if (names.length > 0) {
      ahead = {
        from: before.environment.name,
        to: lane.environment.name,
        services: names,
      };
    }
  }
  const pending = lanes.find((e) => e.pending_changes > 0);
  const deploying = all.some((s) => s.deploying);
  let last = 0;
  for (const s of all) {
    const at = (s.deploying ?? s.latest_release)?.created_at;
    if (at) last = Math.max(last, Date.parse(at));
  }
  const critical =
    alerts.some((a) => a.severity === "critical") || all.some(isFailing);
  const rank = critical
    ? 4
    : deploying
      ? 3
      : alerts.length > 0
        ? 2
        : ahead || pending
          ? 1
          : 0;
  return {
    overview,
    services,
    alerts,
    ahead,
    staged: pending && {
      environment: pending.environment.name,
      count: pending.pending_changes,
    },
    deploying,
    last,
    rank,
  };
}

/** Worst first, then the most recently deployed. */
export const byUrgency = (a: BoardProject, b: BoardProject) =>
  b.rank - a.rank || b.last - a.last;
