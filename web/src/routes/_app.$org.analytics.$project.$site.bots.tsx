import { createFileRoute } from "@tanstack/react-router";
import { BotsView } from "../features/analytics/BotsView";
import { analyticsSearch } from "../features/analytics/loaders";
import { useSiteView } from "../features/analytics/SitePage";

// A site's bots (ADR 0116): who reads it at Dock's proxy, what was left
// out of its visits, and its crawler rules (ADR 0123).
export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/bots",
)({
  validateSearch: analyticsSearch,
  component: Bots,
});

function Bots() {
  const { project, site, range, canEdit } = useSiteView();
  return (
    <BotsView
      project={project}
      site={site.name}
      range={range}
      rules={site.settings.crawlers ?? {}}
      canEdit={canEdit}
    />
  );
}
