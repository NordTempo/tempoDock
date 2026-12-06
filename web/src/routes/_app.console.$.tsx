import { createFileRoute, notFound } from "@tanstack/react-router";

// A console address with no page. Without this, /console/nope would match
// /$org/$project (an org called "console") and wait on it forever; here
// it shows the console's Not found page, inside the console's shell.
export const Route = createFileRoute("/_app/console/$")({
  beforeLoad: () => {
    throw notFound();
  },
});
