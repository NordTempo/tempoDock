import type { components } from "../../api/schema";
import type { EnvRef } from "../../data/types";

// A move of services to another project. The project overview carries the
// one that runs or ended within the hour, for both environments.

export type ServiceMove = components["schemas"]["ServiceMove"];

/** Whether the services still belong where they leave. */
export const isMoving = (m: ServiceMove) =>
  m.status === "rolling_back" ||
  (m.status === "running" && m.step !== "cleanup");

/** Whether services leave this environment in a move, or come to it. */
export const leaves = (m: ServiceMove, env: EnvRef) =>
  m.project === env.project && m.environment === env.environment;

/**
 * What a service of a running move is doing, by the name it still has:
 * undefined for one that doesn't move.
 */
export function movingFact(m: ServiceMove, service: string) {
  const s = m.services?.find((s) => s.service === service);
  if (!s || !isMoving(m)) return undefined;
  const there = m.to_project || "another project";
  if (s.error) return s.error;
  if (m.status === "rolling_back") return "going back to how it was";
  if (s.status === "healthy") return `runs in ${there}`;
  switch (s.how) {
    case "idle":
      return "isn't running, moves along";
    case "beside":
      return `starting in ${there}, still running here`;
    default:
      if (s.status === "waiting") return "about to restart";
      return s.how === "stops"
        ? `restarting in ${there}, its data stays in place`
        : `restarting in ${there}, its requests wait`;
  }
}
