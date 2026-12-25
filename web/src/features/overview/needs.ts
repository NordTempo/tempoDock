import type { EnvironmentView, Problem } from "../../data/types";
import {
  containerState,
  domainState,
  failurePhrase,
  serverState,
} from "../../ui/status.ts";

/** A problem someone has to act on; staged changes only wait. */
export type Trouble = Exclude<Problem, { kind: "staged" }>;

/** One thing that needs someone, where it is and why in a few words. */
export type Need = {
  /** "" when it's about the project, in no one environment. */
  environment: string;
  /** Undefined when it's about the environment itself. */
  service: string | undefined;
  reason: string;
  problem: Trouble;
};

/**
 * The environment a problem is in, a server's being the environment on
 * it; "" for alerts about no one environment.
 */
function problemEnvironment(p: Problem): string {
  if ("service" in p) return p.service.service.environment;
  if (p.kind === "staged") return p.environment.environment.name;
  if (p.kind === "server_offline") return p.environment.name;
  return p.alert.environment ?? "";
}

/** The text with its first letter in upper case. */
export const capital = (text: string) =>
  text.charAt(0).toUpperCase() + text.slice(1);

function reasonOf(p: Trouble): string {
  switch (p.kind) {
    case "crashed":
      return capital(containerState(p.service.service).label);
    case "deploy_failed":
      return `r${p.release.number} ${failurePhrase(p.release)}`;
    case "backup_failed":
      return "Latest backup failed";
    case "domain":
      if (p.domain.private)
        return `${p.domain.hostname}: ${domainState(p.domain).label}`;
      return p.domain.status === "error"
        ? `${p.domain.hostname} has an error`
        : `${p.domain.hostname} waits for DNS`;
    case "server_offline":
      return `Its server is ${serverState(p.environment.server_status).label}`;
    case "alert":
      return p.alert.title;
  }
}

/**
 * The problems that need someone, each with the service it is about.
 * Staged changes and a server being updated don't: the environment says
 * those itself. One about a service or an environment that is gone is
 * its environment's, or the project's.
 */
export function needsOf(
  problems: readonly Problem[],
  environments: readonly EnvironmentView[],
): Need[] {
  return problems.flatMap((problem) => {
    if (problem.kind === "staged") return [];
    if (
      problem.kind === "server_offline" &&
      problem.environment.server_updating
    )
      return [];
    const where = problemEnvironment(problem);
    const env = environments.find((e) => e.environment.name === where);
    const service =
      "service" in problem
        ? problem.service.service.name
        : problem.kind === "alert"
          ? problem.alert.service
          : undefined;
    const known = env?.services.some((s) => s.service.name === service);
    return [
      {
        environment: env ? where : "",
        service: known ? service : undefined,
        reason: reasonOf(problem),
        problem,
      },
    ];
  });
}

/** How many services, environments or projects `needs` are about. */
export const countNeeds = (needs: readonly Need[]) =>
  new Set(needs.map((n) => `${n.environment}/${n.service ?? ""}`)).size;
