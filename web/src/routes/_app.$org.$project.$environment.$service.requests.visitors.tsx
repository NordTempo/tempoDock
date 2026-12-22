import { createFileRoute } from "@tanstack/react-router";
import { siteRedirect } from "../features/analytics/loaders";

// Requests' old Visitors view: its site's page in the Analytics area,
// with the range and filters it was opened with.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/requests/visitors",
)({
  beforeLoad: ({ context: { queryClient }, params, search }) =>
    siteRedirect(queryClient, params, search, ""),
});
