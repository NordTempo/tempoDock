import { createFileRoute, redirect } from "@tanstack/react-router";

// The service's old Requests tab: a view of Monitor now, range and all.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/requests/",
)({
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/monitor/requests",
      params,
      search,
      replace: true,
    });
  },
});
