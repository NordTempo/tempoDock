import { createFileRoute } from "@tanstack/react-router";
import { BotsView } from "../features/analytics/BotsView";
import { analyticsSearch } from "../features/analytics/loaders";
import { useSiteView } from "../features/analytics/SitePage";

// A site's bots (ADR 0116): who reads it at Dock's proxy and what was
// left out of its visits.
export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/bots",
)({
  validateSearch: analyticsSearch,
  component: Bots,
});

function Bots() {
  const { project, site, range } = useSiteView();
  return <BotsView project={project} site={site.name} range={range} />;
}
