import { createFileRoute, redirect } from "@tanstack/react-router";

// An org's old Cloudflare settings page: its DNS page now.
export const Route = createFileRoute("/_app/$org/settings/cloudflare")({
  validateSearch: (s: Record<string, unknown>): { tab?: "redirects" } => ({
    tab: s.tab === "redirects" ? "redirects" : undefined,
  }),
  beforeLoad: ({ params, search }) => {
    throw redirect({
      to: "/$org/settings/dns",
      params,
      search,
      replace: true,
    });
  },
});
