import { isFailing } from "../../data/problems";
import type { ProjectOverview, ServiceView } from "../../data/types";
import type { Alert } from "../alerts/data";
import { stages } from "./pipeline";

/** A project with what the Projects page shows of it, ranked for its order. */
export type HomeProject = {
  overview: ProjectOverview;
  /** The environment its map shows: production, else the last lane. */
  environment: string | undefined;
  services: ServiceView[];
  alerts: Alert[];
  staged: { environment: string; count: number } | undefined;
  deploying: boolean;
  /** Newest release's time, in ms; 0 for a project never deployed. */
  last: number;
  /** 4 critical or failing, 3 deploying, 2 warning, 1 staged. */
  rank: number;
};

/** A project for the Projects page, from its overview and its open alerts. */
export function homeProject(
  overview: ProjectOverview,
  alerts: Alert[],
): HomeProject {
  const { lanes } = stages(overview.environments);
  const all = overview.environments.flatMap((e) => e.services);
  const shown = lanes.at(-1);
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
        : pending
          ? 1
          : 0;
  return {
    overview,
    environment: shown?.environment.name,
    services: shown?.services ?? [],
    alerts,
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
export const byUrgency = (a: HomeProject, b: HomeProject) =>
  b.rank - a.rank || b.last - a.last;
