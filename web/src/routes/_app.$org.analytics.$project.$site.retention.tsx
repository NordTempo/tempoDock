import { createFileRoute } from "@tanstack/react-router";
import {
  type AnalyticsSearch,
  analyticsSearch,
} from "../features/analytics/loaders";
import { RetentionView } from "../features/analytics/RetentionView";
import { useSiteView } from "../features/analytics/SitePage";

// A site's retention (ADR 0122): …/retention?bucket=week, days or weeks
// (picked by the range if not given).
type Search = AnalyticsSearch & { bucket?: "day" | "week" };

export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/retention",
)({
  validateSearch: (s: Record<string, unknown>): Search => ({
    ...analyticsSearch(s),
    bucket: s.bucket === "day" || s.bucket === "week" ? s.bucket : undefined,
  }),
  component: Retention,
});

function Retention() {
  const { project, site, range, filters } = useSiteView();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <RetentionView
      project={project}
      site={site.name}
      range={range}
      filters={filters}
      bucket={search.bucket}
      onBucket={(bucket) =>
        navigate({ search: (s) => ({ ...s, bucket }), replace: true })
      }
    />
  );
}
