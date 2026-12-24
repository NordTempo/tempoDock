import type { QueryClient } from "@tanstack/react-query";
import { redirect } from "@tanstack/react-router";
import { queries } from "../../data/queries";
import type { ProjectOverview } from "../../data/types";
import { startOpen } from "./startOpen";

// Kept apart from ProjectView: route loaders aren't code-split, so what
// they import lands in the first page load.

/**
 * Loads what ProjectView reads: the overview and the project's activity,
 * and for the environments that start open (`named` is the address's)
 * their changes to apply and what uses what, so nothing moves the rows
 * later; someone who can't read those gets the page without. Answers the
 * overview.
 */
export async function loadProject(
  queryClient: QueryClient,
  project: string,
  named?: string,
) {
  const [overview] = await Promise.all([
    queryClient.ensureQueryData(queries.overview(project)),
    queryClient.ensureQueryData(queries.audit({ project })),
  ]);
  const open = startOpen(overview.environments, named);
  await Promise.all(
    overview.environments
      .filter((e) => open.has(e.environment.name))
      .flatMap((e) => {
        const env = { project, environment: e.environment.name };
        return [
          e.pending_changes > 0 &&
            queryClient.ensureQueryData(queries.changes(env)),
          e.services.length + e.databases.length > 1 &&
            queryClient.prefetchQuery(queries.serviceLinks(env)),
        ];
      }),
  );
  return overview;
}

/**
 * The environment a project's settings and new services start on when the
 * address names none: the first production one, else the first that isn't a
 * preview.
 */
export function defaultEnvironment(overview: ProjectOverview) {
  const envs = overview.environments;
  return (
    envs.find((e) => e.environment.kind === "production") ??
    envs.find((e) => !e.environment.preview) ??
    envs[0]
  )?.environment.name;
}

/**
 * A shared database's project has one page, the database's: goes there
 * from the project's own addresses, unless it is archived.
 */
export function toSharedDatabase(
  org: string,
  overview: ProjectOverview,
  named?: string,
) {
  const { name, kind, archived_at } = overview.project;
  const environments = overview.environments.filter(
    (e) => e.services.length > 0,
  );
  const live = environments.find(
    (e) =>
      e.environment.name ===
      (named ?? defaultEnvironment({ ...overview, environments })),
  );
  if (kind === "database" && !archived_at && live)
    throw redirect({
      to: "/$org/$project/$environment/$service",
      params: {
        org,
        project: name,
        environment: live.environment.name,
        service: name,
      },
      replace: true,
    });
}
