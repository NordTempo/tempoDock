import { createFileRoute } from "@tanstack/react-router";
// The route's own options come from loaders, not data: what they import
// stays in the first bundle.
import {
  type AnalyticsSearch,
  analyticsSearch,
  type SessionFlag,
  sessionFlags,
} from "../features/analytics/loaders";
import { SessionsView } from "../features/analytics/SessionsView";
import { useSiteView } from "../features/analytics/SitePage";

// A site's sessions (ADR 0120): …/sessions?only=goal&only=slow, only the
// flags every session listed has.
type Search = AnalyticsSearch & { only?: SessionFlag[] };

export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/sessions",
)({
  validateSearch: (s: Record<string, unknown>): Search => {
    const raw = Array.isArray(s.only) ? s.only : [s.only];
    const only = sessionFlags.filter((f) => raw.includes(f));
    return { ...analyticsSearch(s), only: only.length ? only : undefined };
  },
  component: Sessions,
});

function Sessions() {
  const { project, site, range, filters } = useSiteView();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <SessionsView
      project={project}
      site={site.name}
      range={range}
      filters={filters}
      only={search.only ?? []}
      onOnly={(only) =>
        navigate({
          search: (s) => ({ ...s, only: only.length ? only : undefined }),
          replace: true,
        })
      }
    />
  );
}
