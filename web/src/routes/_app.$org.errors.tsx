import { createFileRoute, retainSearchParams } from "@tanstack/react-router";
import { ChangesView, useChanges } from "../features/errors/ChangesView";
import { type ErrorFilter, errorsQuery } from "../features/errors/data";
import { ErrorsPicker } from "../features/errors/ErrorsView";
import { Page, PageBar } from "../ui/kit";

// The org's errors (ADR 2026-12-18-errors-page-shows-what-changed): what
// changed since you last looked, next to the releases that went live.
const text = (v: unknown) => (typeof v === "string" && v ? v : undefined);

export const Route = createFileRoute("/_app/$org/errors")({
  validateSearch: (s: Record<string, unknown>): ErrorFilter => ({
    project: text(s.project),
    environment: text(s.environment),
    service: text(s.service),
    all: s.all === true || s.all === "1" || undefined,
  }),
  search: { middlewares: [retainSearchParams(["project"])] },
  loaderDeps: ({ search }) => search,
  loader: ({ context: { queryClient }, deps, cause }) =>
    cause === "stay"
      ? undefined
      : queryClient.fetchQuery(errorsQuery({ ...deps, since: "seen" })),
  component: Errors,
});

function Errors() {
  const filter = Route.useSearch();
  const navigate = Route.useNavigate();
  const changes = useChanges(filter);
  const onFilter = (next: ErrorFilter) =>
    navigate({ search: next, replace: true });
  return (
    <>
      <PageBar
        title="Errors"
        actions={
          changes && (
            <ErrorsPicker
              facets={changes.list.facets ?? []}
              filter={filter}
              onFilter={onFilter}
            />
          )
        }
      />
      <Page>
        {changes && (
          <ChangesView changes={changes} filter={filter} onFilter={onFilter} />
        )}
      </Page>
    </>
  );
}
