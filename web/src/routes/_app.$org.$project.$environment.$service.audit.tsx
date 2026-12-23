import { createFileRoute, redirect } from "@tanstack/react-router";

// The service's old Activity tab: Releases' second section now.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/audit",
)({
  beforeLoad: ({ params }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/releases",
      params,
      hash: "activity",
      replace: true,
    });
  },
});
