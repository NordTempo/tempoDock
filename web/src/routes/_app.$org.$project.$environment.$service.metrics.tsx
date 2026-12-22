import { createFileRoute, redirect } from "@tanstack/react-router";

// The service's old Metrics tab: Monitor's Resources now.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/metrics",
)({
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/monitor/resources",
      params,
      search,
      replace: true,
    });
  },
});
