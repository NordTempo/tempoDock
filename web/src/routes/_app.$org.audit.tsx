import { createFileRoute, redirect } from "@tanstack/react-router";
import { validateAuditSearch } from "../features/audit/search";

// Activity's oldest address: the page itself now, with the filters it was
// opened with.
export const Route = createFileRoute("/_app/$org/audit")({
  validateSearch: validateAuditSearch,
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/activity",
      params,
      search,
      replace: true,
    });
  },
});
