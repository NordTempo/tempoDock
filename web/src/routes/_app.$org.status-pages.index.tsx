import { createFileRoute, redirect } from "@tanstack/react-router";

// The older address of Status: bookmarks and links keep working.
export const Route = createFileRoute("/_app/$org/status-pages/")({
  beforeLoad: ({ params }) => {
    throw redirect({ to: "/$org/status", params, replace: true });
  },
});
