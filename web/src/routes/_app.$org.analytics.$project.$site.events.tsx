import { createFileRoute } from "@tanstack/react-router";
import { EventsView } from "../features/analytics/EventsView";
import {
  type AnalyticsSearch,
  analyticsSearch,
} from "../features/analytics/loaders";
import { useSiteView } from "../features/analytics/SitePage";

// A site's custom events (ADR 0121): …/events?event=signup, the event
// whose properties show (the most frequent if none).
type Search = AnalyticsSearch & { event?: string };

export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/events",
)({
  validateSearch: (s: Record<string, unknown>): Search => ({
    ...analyticsSearch(s),
    event: typeof s.event === "string" && s.event ? s.event : undefined,
  }),
  component: Events,
});

function Events() {
  const { project, site, range, filters } = useSiteView();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <EventsView
      project={project}
      site={site.name}
      range={range}
      filters={filters}
      event={search.event}
      onEvent={(event) =>
        navigate({ search: (s) => ({ ...s, event }), replace: true })
      }
    />
  );
}
