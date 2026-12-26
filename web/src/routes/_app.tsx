import { createFileRoute, redirect } from "@tanstack/react-router";
import { setInConsole } from "../api/client";
import { askOrgsEarly } from "../data/earlyOrgs";
import { queries } from "../data/queries";
import { Shell, ShellPending } from "../shell/Shell";

// Pathless layout for everything behind login: sidebar, palette, live updates.
export const Route = createFileRoute("/_app")({
  beforeLoad: async ({
    context: { queryClient },
    location,
    preload,
    matches,
    abortController,
  }) => {
    if (!preload)
      setInConsole(
        location.pathname === "/console" ||
          location.pathname.startsWith("/console/"),
      );
    const me = queryClient.ensureQueryData(queries.session());
    const early =
      !preload && matches.some((m) => m.routeId === "/_app/$org")
        ? askOrgsEarly(queryClient, abortController.signal)
        : undefined;
    const session = await me;
    if (!session) {
      throw redirect({ to: "/login", search: { redirect: location.href } });
    }
    // that requires a second factor (ADR 0057) the session didn't use
    if (!session.org && session.kind === "user") {
      if (!session.two_factor_required) {
        throw redirect({ to: "/no-org" });
      }
      if (location.pathname !== "/account") throw redirect({ to: "/account" });
    }
    await early?.();
  },
  // The sidebar lists the projects and the org switcher the caller's
  // organizations. Every project's services (the sidebar tree, the
  // palette) load in the background: a slow or failing project fills in
  // or fails on its own page, without holding up the shell.
  loader: async ({ context: { queryClient }, location }) => {
    const session = await queryClient.ensureQueryData(queries.session());
    if (session?.kind === "user" && !session.org) return;
    if (location.pathname.startsWith("/console")) return;
    const [projects] = await Promise.all([
      queryClient.ensureQueryData(queries.projects()),
      session?.platform && queryClient.ensureQueryData(queries.servers()),
      queryClient.ensureQueryData(queries.orgs()),
    ]);
    for (const p of projects) {
      void queryClient.prefetchQuery(queries.overview(p.name));
    }
  },
  component: Shell,
  // A slow first load shows the shell as it will look (top bar, left
  // column, the page's header), not a blank page.
  pendingComponent: ShellPending,
  pendingMs: 300,
});
