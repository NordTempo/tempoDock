import { createFileRoute } from "@tanstack/react-router";
import { servicePath } from "../data/queries";
import { type TraceFilter, tracesQuery } from "../data/traces";
import { pickedSpan, viewSpan } from "../features/monitor/range";
import { TracesView } from "../features/traces/TracesView";

type Search = Pick<
  TraceFilter,
  "slowest" | "errors" | "route" | "release" | "host" | "refused"
>;

const on = (v: unknown) => v === true || v === 1 || v === "1" || undefined;

// Monitor's Traces view (ADR 0075): the service's traces in the range or
// the stretch picked on the charts, opening in place, or with ?host= the
// calls it made to a site. The filter is the address, so a list can be
// shared.
// /shop/production/web/monitor/traces?range=7d&slowest=1&errors=1&release=42
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/monitor/traces/",
)({
  validateSearch: (s: Record<string, unknown>): Search => ({
    slowest: on(s.slowest),
    errors: on(s.errors),
    route: typeof s.route === "string" && s.route ? s.route : undefined,
    release:
      typeof s.release === "number" && s.release > 0 ? s.release : undefined,
    host: typeof s.host === "string" && s.host ? s.host : undefined,
    refused: on(s.refused),
  }),
  loaderDeps: ({ search }) => search,
  loader: async ({ context: { queryClient }, params, deps }) => {
    const { slowest, errors, route, release, host, refused } = deps;
    const [from, to] = viewSpan(deps);
    const filter: TraceFilter = {
      slowest,
      errors,
      route,
      release,
      host,
      refused: host ? refused : undefined,
      since: new Date(from).toISOString(),
      until: pickedSpan(deps) && new Date(to).toISOString(),
    };
    await queryClient.ensureQueryData(tracesQuery(servicePath(params), filter));
    return filter;
  },
  component: Traces,
});

function Traces() {
  const ref = servicePath(Route.useParams());
  const filter = Route.useLoaderData();
  const navigate = Route.useNavigate();
  return (
    <TracesView
      serviceRef={ref}
      filter={filter}
      onFilter={(f) =>
        navigate({
          search: (s) => ({
            ...s,
            slowest: f.slowest || undefined,
            errors: f.errors || undefined,
            route: f.route || undefined,
            release: f.release || undefined,
            host: f.host,
            refused: f.refused || undefined,
          }),
          replace: true,
        })
      }
    />
  );
}
