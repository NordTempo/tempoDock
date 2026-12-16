import { createFileRoute, redirect } from "@tanstack/react-router";

// The console's old Cloudflare page: the DNS page now.
export const Route = createFileRoute("/_app/console/cloudflare")({
  validateSearch: (s: Record<string, unknown>): { tab?: "redirects" } => ({
    tab: s.tab === "redirects" ? "redirects" : undefined,
  }),
  beforeLoad: ({ search }) => {
    throw redirect({ to: "/console/dns", search, replace: true });
  },
});
