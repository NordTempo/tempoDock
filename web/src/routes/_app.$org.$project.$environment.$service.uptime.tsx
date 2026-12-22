import { createFileRoute, redirect } from "@tanstack/react-router";

// The service's old Uptime tab: part of Monitor's Resources now.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/uptime",
)({
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/monitor/resources",
      params,
      search,
      hash: "uptime",
      replace: true,
    });
  },
});
