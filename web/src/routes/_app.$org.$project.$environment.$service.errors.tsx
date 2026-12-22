import { createFileRoute, redirect } from "@tanstack/react-router";

// The service's old Errors tab: a view of Monitor now.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/errors",
)({
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/monitor/errors",
      params,
      search,
      replace: true,
    });
  },
});
