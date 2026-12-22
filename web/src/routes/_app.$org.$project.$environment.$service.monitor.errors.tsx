import { createFileRoute } from "@tanstack/react-router";
import { servicePath } from "../data/queries";
import { errorsQuery } from "../features/errors/data";
import { ErrorsView } from "../features/errors/ErrorsView";
import { pickedSpan } from "../features/monitor/range";

// Monitor's Errors view (ADR 0062): the org's errors view fixed to this
// service: its issues from the browser, its logs and 5xx spikes, those
// seen in the stretch picked on the charts. …/monitor/errors?all=1 shows
// resolved ones too.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service/monitor/errors",
)({
  validateSearch: (s: Record<string, unknown>): { all?: boolean } => ({
    all: s.all === true || s.all === "1" || undefined,
  }),
  loaderDeps: ({ search: { all } }) => ({ all }),
  loader: ({ context: { queryClient }, params, deps }) =>
    queryClient.ensureQueryData(
      errorsQuery({ ...servicePath(params), all: deps.all }),
    ),
  component: ErrorsTab,
});

function ErrorsTab() {
  const ref = servicePath(Route.useParams());
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <ErrorsView
      filter={{ ...ref, all: search.all }}
      during={pickedSpan(search)}
      onFilter={(next) =>
        navigate({
          search: (s) => ({ ...s, all: next.all || undefined }),
          replace: true,
        })
      }
    />
  );
}
