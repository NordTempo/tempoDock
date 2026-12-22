import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { servicePath, useReleaseHistory, useService } from "../data/queries";
import { pickedSpan } from "../features/monitor/range";
import { releaseAt } from "../features/monitor/signals";
import {
  type LogFilter,
  LogsPane,
  noFilter,
} from "../features/service/LogsPane";

type LogSearch = {
  release?: number;
  build?: boolean;
  level?: "warn" | "error";
  q?: string;
  follow?: boolean;
  tail?: number;
};

// Monitor's first view: the service's logs, live, or those of the stretch
// picked on the charts, from the release that was live then. Filters live
// in the URL so a filtered view can be shared.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/monitor/",
)({
  validateSearch: (search: Record<string, unknown>): LogSearch => ({
    release:
      typeof search.release === "number" && search.release > 0
        ? search.release
        : undefined,
    build: search.build === true ? true : undefined,
    level:
      search.level === "warn" || search.level === "error"
        ? search.level
        : undefined,
    q: typeof search.q === "string" && search.q ? search.q : undefined,
    follow: typeof search.follow === "boolean" ? search.follow : undefined,
    tail:
      typeof search.tail === "number" &&
      Number.isInteger(search.tail) &&
      search.tail >= 0
        ? search.tail
        : undefined,
  }),
  component: LogsView,
});

// Where the charts stay in view over the logs (.monitor-stuck). A smaller
// window starts at the charts instead of scrolling past them to the
// newest line.
const chartsStay = "(min-width: 768px) and (min-height: 700px)";

function LogsView() {
  const ref = servicePath(Route.useParams());
  const search = Route.useSearch();
  const { deploying } = useService(ref);
  const releases = useReleaseHistory(ref);
  const navigate = useNavigate({ from: Route.fullPath });
  const picked = search.build ? undefined : pickedSpan(search);
  const follows = !!search.build || matchMedia(chartsStay).matches;
  const filter: LogFilter = {
    release:
      search.release ?? (picked && releaseAt(releases, picked)?.number) ?? null,
    build: search.build ?? false,
    level: search.level ?? null,
    query: search.q ?? "",
    follow: search.follow ?? follows,
    tail: search.tail ?? noFilter.tail,
    during: picked ?? null,
  };

  const cli = [
    "dock logs",
    filter.build && "--build",
    filter.release && `-r ${filter.release}`,
    !filter.build && !picked && `-f -n ${filter.tail}`,
    picked &&
      `-n 0 --since ${new Date(picked[0]).toISOString()} --until ${new Date(picked[1]).toISOString()}`,
    `-s ${ref.service} -e ${ref.environment}`,
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <LogsPane
      key={`${deploying?.number}:${deploying?.status}`}
      serviceRef={ref}
      filter={filter}
      onFilter={(next) =>
        navigate({
          search: (s) => ({
            ...s,
            release:
              next.release === filter.release
                ? search.release
                : (next.release ?? undefined),
            build: next.build || undefined,
            level: next.level ?? undefined,
            q: next.query || undefined,
            follow: next.follow === follows ? undefined : next.follow,
            tail: next.tail === noFilter.tail ? undefined : next.tail,
          }),
          replace: true,
          resetScroll: false,
        })
      }
      cli={cli}
    />
  );
}
