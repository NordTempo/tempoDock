import { createFileRoute } from "@tanstack/react-router";
import { isOrgAdmin, queries } from "../data/queries";
import { orgQueries } from "../features/org/data";
import { EnvironmentsPage } from "../features/org/EnvironmentsPage";

// The environments an organization has and the servers they run on, for its admins.
export const Route = createFileRoute("/_app/$org/settings/environments")({
  loader: async ({ context: { queryClient } }) => {
    const session = await queryClient.ensureQueryData(queries.session());
    if (session && isOrgAdmin(session)) {
      await Promise.all([
        queryClient.ensureQueryData(orgQueries.environments()),
        queryClient.ensureQueryData(orgQueries.servers()),
      ]);
    }
  },
  component: EnvironmentsPage,
});
