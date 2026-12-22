import { createFileRoute, redirect } from "@tanstack/react-router";

// Requests' old Traces view: Monitor's Traces now, filters and all.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/requests/traces/",
)({
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/monitor/traces",
      params,
      search,
      replace: true,
    });
  },
});
