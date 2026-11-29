import { createFileRoute } from "@tanstack/react-router";
import { DataAccessPage } from "../features/access/DataAccessPage";
import { accessQueries } from "../features/access/data";
import { orgQueries } from "../features/org/data";

// Settings › Data access: who can read or change the data in the org's
// database services, from their groups' and their own grants.
export const Route = createFileRoute("/_app/$org/settings/data-access")({
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.ensureQueryData(accessQueries.dataGrants()),
      queryClient.ensureQueryData(accessQueries.groups()),
      queryClient.ensureQueryData(accessQueries.roles()),
      queryClient.ensureQueryData(accessQueries.customRoles()),
      queryClient.ensureQueryData(orgQueries.members()),
    ]),
  component: DataAccessPage,
});
