import { createFileRoute, notFound } from "@tanstack/react-router";
import { errorIssueQuery } from "../features/errors/data";
import { IssuePage } from "../features/errors/IssuePage";

// One error issue (ADR 2026-12-18-errors-page-shows-what-changed): the
// page alerts link to, outside the Errors list.
export const Route = createFileRoute("/_app/$org/errors_/$id")({
  loader: ({ context: { queryClient }, params }) => {
    const id = Number(params.id);
    if (!Number.isInteger(id) || id < 1)
      throw notFound({ routeId: "/_app/$org" });
    return queryClient.ensureQueryData(errorIssueQuery(id));
  },
  component: () => <IssuePage id={Number(Route.useParams().id)} />,
});
