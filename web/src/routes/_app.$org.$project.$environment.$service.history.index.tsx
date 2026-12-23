import { createFileRoute, redirect } from "@tanstack/react-router";

// The service's old History tab: Releases now.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/history/",
)({
  beforeLoad: ({ params, location }) => {
    throw redirect({
      to: "/$org/$project/$environment/$service/releases",
      params,
      hash: location.hash,
      replace: true,
    });
  },
});
