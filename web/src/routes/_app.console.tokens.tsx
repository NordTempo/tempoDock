import { createFileRoute } from "@tanstack/react-router";
import { ConsoleTabs } from "../features/console/ConsoleTabs";
import { PlatformTokensPage } from "../features/console/PlatformTokens";
import { platformTokensQuery } from "../features/console/tokens";

// The platform's tokens (ADR 0080): platform tokens, platform logins and
// legacy tokens to split.
export const Route = createFileRoute("/_app/console/tokens")({
  loader: ({ context: { queryClient } }) =>
    queryClient.ensureQueryData(platformTokensQuery()),
  component: Tabbed,
});

function Tabbed() {
  return (
    <ConsoleTabs>
      <PlatformTokensPage />
    </ConsoleTabs>
  );
}
