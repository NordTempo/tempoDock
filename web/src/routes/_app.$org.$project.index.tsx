import { useSuspenseQuery } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import { queries } from "../data/queries";
import { ArchivedProject } from "../features/overview/Archived";
import { loadProject, toSharedDatabase } from "../features/overview/load";
import { Export } from "../features/overview/ProjectSettings";
import { ProjectView } from "../features/overview/ProjectView";

// A project's address: every environment in it, production open, or the
// whole project's activity with ?tab=activity.
export const Route = createFileRoute("/_app/$org/$project/")({
  validateSearch: (search: Record<string, unknown>): { tab?: "activity" } => ({
    tab: search.tab === "activity" ? "activity" : undefined,
  }),
  loader: async ({ context: { queryClient }, params }) => {
    const overview = await loadProject(queryClient, params.project);
    toSharedDatabase(params.org, overview);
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
