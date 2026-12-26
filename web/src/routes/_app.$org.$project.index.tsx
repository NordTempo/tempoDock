import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import { queries } from "../data/queries";
import { ArchivedProject } from "../features/overview/Archived";
import { loadProject, toSharedDatabase } from "../features/overview/load";
import { Export } from "../features/overview/ProjectSettings";
import { ProjectView } from "../features/overview/ProjectView";

// A project's address: every environment in it, production open, or the
// whole project's activity with ?tab=activity. Activity loads only where
// it shows: on that tab and on an archived project's page.
export const Route = createFileRoute("/_app/$org/$project/")({
  validateSearch: (search: Record<string, unknown>): { tab?: "activity" } => ({
    tab: search.tab === "activity" ? "activity" : undefined,
  }),
  loaderDeps: ({ search: { tab } }) => ({ tab }),
  loader: async ({ context: { queryClient }, params, deps }) => {
    const loadActivity = () =>
      queryClient.ensureQueryData(queries.audit({ project: params.project }));
    const [overview] = await Promise.all([
      loadProject(queryClient, params.project),
      deps.tab === "activity" && loadActivity(),
    ]);
    toSharedDatabase(params.org, overview);
    if (overview.project.archived_at) await loadActivity();
    return overview;
  },
  component: Overview,
});

function Overview() {
  const { project } = Route.useParams();
  const { tab } = Route.useSearch();
  const archived = useSuspenseQuery({
    ...queries.overview(project),
    select: (o) => !!o.project.archived_at,
  }).data;
  if (archived) {
    return (
      <ArchivedProject project={project}>
        <Export project={project} />
      </ArchivedProject>
    );
  }
  return <ProjectView project={project} page={tab} />;
}
