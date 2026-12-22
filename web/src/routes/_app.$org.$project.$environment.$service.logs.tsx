import { createFileRoute, redirect } from "@tanstack/react-router";

// The service's old Logs tab: Monitor's first view now, with its filters.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/logs",
)({
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/monitor",
      params,
      search,
      replace: true,
    });
  },
});
