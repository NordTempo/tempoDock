import { createFileRoute, retainSearchParams } from "@tanstack/react-router";
import { type ErrorFilter, errorsQuery } from "../features/errors/data";
import { ErrorsPicker } from "../features/errors/ErrorsView";
import { OrgErrors, useOpenErrors } from "../features/errors/OrgErrors";
import { Page, PageBar } from "../ui/kit";

// The org's errors (ADR 2026-12-25-errors-now-and-stopped): what is
// happening now, and what stopped.
const text = (v: unknown) => (typeof v === "string" && v ? v : undefined);

export const Route = createFileRoute("/_app/$org/errors")({
  validateSearch: (s: Record<string, unknown>): ErrorFilter => ({
    project: text(s.project),
    environment: text(s.environment),
    service: text(s.service),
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
  const errors = useOpenErrors(filter);
  const onFilter = (next: ErrorFilter) =>
    navigate({ search: next, replace: true });
  return (
    <>
      <PageBar
        title="Errors"
        actions={
          errors.data && (
            <ErrorsPicker
              facets={errors.data.facets ?? []}
              filter={filter}
              onFilter={onFilter}
            />
          )
        }
      />
      <Page>
        {errors.data && (
          <OrgErrors errors={errors} filter={filter} onFilter={onFilter} />
        )}
      </Page>
    </>
  );
}
