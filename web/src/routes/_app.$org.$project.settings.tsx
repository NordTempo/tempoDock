import { createFileRoute, Outlet } from "@tanstack/react-router";
import { queries, useProjectOverview } from "../data/queries";
import { defaultEnvironment } from "../features/overview/load";
import { ProjectHeader } from "../features/overview/ProjectHeader";
import { SettingsRail } from "../features/overview/SettingsRail";

// A project's Settings tab: the project page's header, the column that
// picks whose settings show (the project's own, or one environment's,
// ?env=) and those settings beside it.
export const Route = createFileRoute("/_app/$org/$project/settings")({
  validateSearch: (search: Record<string, unknown>): { env?: string } => ({
    env: typeof search.env === "string" && search.env ? search.env : undefined,
  }),
  loader: ({ context: { queryClient }, params }) =>
    queryClient.ensureQueryData(queries.overview(params.project)),
  component: ProjectSettings,
});

function ProjectSettings() {
  const { project } = Route.useParams();
  const { env } = Route.useSearch();
  const overview = useProjectOverview(project);
  const picked = overview.environments.some((e) => e.environment.name === env)
    ? env
    : undefined;
  return (
    <>
      <ProjectHeader
        project={project}
        environment={picked ?? defaultEnvironment(overview)}
        tab={picked ? "settings" : "project"}
      />
      <div className="mx-auto flex w-full max-w-page min-w-0 flex-1 flex-col md:flex-row">
        <SettingsRail project={project} />
        <div className="flex min-w-0 flex-1 flex-col">
          <Outlet />
        </div>
      </div>
    </>
  );
}
