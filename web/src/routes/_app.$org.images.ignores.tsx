import {
  createFileRoute,
  Link,
  retainSearchParams,
} from "@tanstack/react-router";
import { imageQueries, useIgnores } from "../features/images/data";
import { IgnoresTable } from "../features/images/IgnoresTable";
import { useOrg } from "../shell/location";
import { ProjectPicker, projectSearch } from "../shell/scope";
import { Page, PageBar } from "../ui/kit";

// Every vulnerability ignore in the org (ADR 0074, mock L1): one place
// to review the exceptions. They are made from an image's findings.
export const Route = createFileRoute("/_app/$org/images/ignores")({
  validateSearch: projectSearch,
  search: { middlewares: [retainSearchParams(["project"])] },
  loader: ({ context: { queryClient } }) =>
    queryClient.ensureQueryData(imageQueries.ignores()),
  component: Ignores,
});

function Ignores() {
  const org = useOrg();
  const { project } = Route.useSearch();
  const ignores = useIgnores().filter(
    (ig) => !project || !ig.project || ig.project === project,
  );
  return (
    <>
      <PageBar
        parent={
          <Link
            to="/$org/images"
            params={{ org }}
            className="-my-[3px] inline-flex min-h-[24px] items-center hover:text-fg"
          >
            Images
          </Link>
        }
        title="Ignored vulnerabilities"
        actions={<ProjectPicker to="/$org/images/ignores" project={project} />}
      />
      <Page gap="gap-3">
        {ignores.length === 0 ? (
          <p className="text-mut">
            Nothing is ignored. Open an image, then All, to ignore one of its
            vulnerabilities.
          </p>
        ) : (
          <>
            <IgnoresTable ignores={ignores} />
            <p className="text-xs text-mut">
              Expired ignores no longer apply and go after 30 days.
            </p>
          </>
        )}
      </Page>
    </>
  );
}
