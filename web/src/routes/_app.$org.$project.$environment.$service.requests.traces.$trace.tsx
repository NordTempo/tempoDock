import { createFileRoute, redirect } from "@tanstack/react-router";

// A trace's old address under Requests.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/requests/traces/$trace",
)({
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/monitor/traces/$trace",
      params,
      search,
      replace: true,
    });
  },
});
