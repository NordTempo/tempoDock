import { createFileRoute } from "@tanstack/react-router";
import { siteRedirect } from "../features/analytics/loaders";

// The service's old Analytics tab: its site's page in the Analytics area,
// with the site, range and filters it was opened with.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/analytics",
)({
  beforeLoad: ({ context: { queryClient }, params, search }) =>
    siteRedirect(queryClient, params, search, ""),
});
