import { createFileRoute } from "@tanstack/react-router";
import type { AnalyticsSearch } from "../features/analytics/data";
import { analyticsSearch, devices } from "../features/analytics/loaders";
import { ReplayPlayer } from "../features/analytics/ReplayPlayer";

// A session replay (ADR 0037, phase A3), inside its site's page:
type Search = AnalyticsSearch & {
  t?: number;
  at?: number;
  errors?: boolean;
  device?: string;
};

export const Route = createFileRoute(
  "/_app/$org/analytics/$project/$site/replays/$replay",
)({
  validateSearch: (s: Record<string, unknown>): Search => ({
    ...analyticsSearch(s),
    errors: s.errors === true ? true : undefined,
    device: devices.includes(s.device as string)
      ? (s.device as string)
      : undefined,
    t: typeof s.t === "number" && s.t >= 0 ? s.t : undefined,
    at: typeof s.at === "number" && s.at > 0 ? s.at : undefined,
  }),
  component: Replay,
});

function Replay() {
  const params = Route.useParams();
  const { t, at, ...list } = Route.useSearch();
  return (
    <ReplayPlayer
      project={params.project}
      site={params.site}
      replay={params.replay}
      at={t}
      atTime={at}
      list={list}
    />
  );
}
