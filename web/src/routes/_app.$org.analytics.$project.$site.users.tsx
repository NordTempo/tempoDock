import { createFileRoute } from "@tanstack/react-router";
import {
  type AnalyticsSearch,
  analyticsSearch,
} from "../features/analytics/loaders";
import { useSiteView } from "../features/analytics/SitePage";
import { UsersView } from "../features/analytics/UsersView";

// A site's users (ADR 0122): …/users?user=<id>, the person whose profile
// shows (the first if none).
type Search = AnalyticsSearch & { user?: string };

export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/users",
)({
  validateSearch: (s: Record<string, unknown>): Search => ({
    ...analyticsSearch(s),
    user: typeof s.user === "string" && s.user ? s.user : undefined,
  }),
  component: Users,
});

function Users() {
  const { project, site, range, filters } = useSiteView();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <UsersView
      project={project}
      site={site.name}
      range={range}
      filters={filters}
      user={search.user}
      onUser={(user) =>
        navigate({ search: (s) => ({ ...s, user }), replace: true })
      }
    />
  );
}
