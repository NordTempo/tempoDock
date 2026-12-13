import { createFileRoute, redirect } from "@tanstack/react-router";

// Project settings was a page of its own; the project's own settings are
// the top of its Settings tab now. Old links (#archive...) land there.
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
