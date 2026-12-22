import { createFileRoute, redirect } from "@tanstack/react-router";

// The old Traffic tab: Monitor's Requests now, range and all.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/traffic",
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
