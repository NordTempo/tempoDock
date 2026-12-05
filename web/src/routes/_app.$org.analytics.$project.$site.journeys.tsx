import { createFileRoute } from "@tanstack/react-router";
import { JourneysView } from "../features/analytics/JourneysView";
import {
  type AnalyticsSearch,
  analyticsSearch,
} from "../features/analytics/loaders";
import { useSiteView } from "../features/analytics/SitePage";

// The paths a site's visitors took (ADR 0120): …/journeys?steps=3.
type Search = AnalyticsSearch & { steps?: number };

export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/journeys",
)({
  validateSearch: (s: Record<string, unknown>): Search => {
    const steps = Number(s.steps);
    return {
      ...analyticsSearch(s),
      steps:
        Number.isInteger(steps) && steps >= 2 && steps <= 5 && steps !== 4
          ? steps
          : undefined,
    };
  },
  component: Journeys,
});

function Journeys() {
  const { project, site, range, filters, canEdit } = useSiteView();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <JourneysView
      project={project}
      site={site.name}
      range={range}
      filters={filters}
      steps={search.steps ?? 4}
      onSteps={(steps) =>
        navigate({
          search: (s) => ({ ...s, steps: steps === 4 ? undefined : steps }),
          replace: true,
        })
      }
      canEdit={canEdit}
      kept={{ range: search.range, cmp: search.cmp, f: search.f }}
    />
  );
}
