import { createFileRoute } from "@tanstack/react-router";
import { cloudflareQuery, redirectsQuery } from "../features/cloudflare/data";
import { ConsoleTabs } from "../features/console/ConsoleTabs";
import { DnsPage } from "../features/dns/DnsPage";
import { dnsQuery } from "../features/dns/data";

// The platform's DNS connections: Cloudflare's (Dock's address, server
// tunnels, ADR 0036, 0062) and other providers', with the zones shared
// with organizations; ?tab=redirects holds the platform's redirects
// (ADR 0068).
export const Route = createFileRoute("/_app/console/dns")({
  validateSearch: (s: Record<string, unknown>): { tab?: "redirects" } => ({
    tab: s.tab === "redirects" ? "redirects" : undefined,
  }),
  loader: ({ context: { queryClient } }) =>
    Promise.all([
      queryClient.ensureQueryData(cloudflareQuery("platform")),
      queryClient.ensureQueryData(dnsQuery("platform")),
      queryClient.ensureQueryData(redirectsQuery("platform")),
    ]),
  component: function Dns() {
    const { tab = "connections" } = Route.useSearch();
    return (
      <ConsoleTabs>
        <DnsPage scope="platform" tab={tab} />
      </ConsoleTabs>
    );
  },
});
