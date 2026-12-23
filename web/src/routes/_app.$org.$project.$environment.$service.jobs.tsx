import { createFileRoute, redirect } from "@tanstack/react-router";

// The service's old Jobs tab: part of Run now.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/jobs",
)({
  beforeLoad: ({ params, location }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/run",
      params,
      hash: location.hash,
      replace: true,
    });
  },
});
