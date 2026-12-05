import { createFileRoute } from "@tanstack/react-router";
import { analyticsSearch } from "../features/analytics/loaders";
import { PagesView } from "../features/analytics/PagesView";
import { useSiteView } from "../features/analytics/SitePage";

// A site's pages (ADR 0121): visitors, time on page, bounces, exits, LCP.
export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/pages",
)({
  validateSearch: analyticsSearch,
  component: Pages,
});

function Pages() {
  const { project, site, range, filters } = useSiteView();
  return (
    <PagesView
      project={project}
      site={site.name}
      range={range}
      filters={filters}
    />
  );
}
