import { createFileRoute } from "@tanstack/react-router";
import { cloudflareQuery, redirectsQuery } from "../features/cloudflare/data";
import { DnsPage } from "../features/dns/DnsPage";
import { dnsQuery } from "../features/dns/data";

// The org's own DNS connections, Cloudflare's (ADR 0062) and other
// providers': domains from its own zones, and its redirects (ADR 0068,
// ?tab=redirects). The platform's are the console's.
export const Route = createFileRoute("/_app/$org/settings/dns")({
  validateSearch: (s: Record<string, unknown>): { tab?: "redirects" } => ({
    tab: s.tab === "redirects" ? "redirects" : undefined,
  }),
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.ensureQueryData(cloudflareQuery("org")),
      queryClient.ensureQueryData(dnsQuery("org")),
      queryClient.ensureQueryData(redirectsQuery("org")),
    ]),
  component: function Dns() {
    const { tab = "connections" } = Route.useSearch();
    return <DnsPage scope="org" tab={tab} />;
  },
});
