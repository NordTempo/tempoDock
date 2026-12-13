import { createFileRoute, redirect } from "@tanstack/react-router";

// Opens the project's own settings on its Settings tab, at the same #hash.
export const Route = createFileRoute("/_app/$org/$project/project-settings")({
  beforeLoad: ({ params, location }) => {
    throw redirect({
      to: "/$org/$project/settings",
      params,
      hash: location.hash,
      replace: true,
    });
  },
});
