import {
  createFileRoute,
  notFound,
  Outlet,
  useMatches,
} from "@tanstack/react-router";
import {
  findService,
  queries,
  servicePath,
  useCanDeploy,
} from "../data/queries";
import {
  DropOverlay,
  openDeploy,
  useDropTarget,
} from "../features/deploy/start";
import { ServiceBar, ServiceTabs } from "../features/service/ServiceHeader";
import { RoutePending } from "../shell/Shell";
import { useResizeObserver } from "../ui/hooks";
import { Page } from "../ui/kit";

// Service layout: header bar and tabs stay put while tabs swap below.
// Addressed by name, like the API: /shop/production/api.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service",
)({
  loader: async ({ context: { queryClient }, params }) => {
    const overview = await queryClient.ensureQueryData(
      queries.overview(params.project),
    );
    if (!findService(overview, params))
      throw notFound({ routeId: "/_app/$org" });
    await Promise.all([
      queryClient.ensureQueryData(queries.releases(params)),
      queryClient.ensureQueryData(queries.changes(params)),
      queryClient.ensureQueryData(queries.volumes(params)),
    ]);
  },
  component: ServiceLayout,
  // A slow service shows its header and tabs from the address meanwhile,
  // inside the shell, instead of holding the last page.
  pendingComponent: RoutePending,
});

function ServiceLayout() {
  const ref = servicePath(Route.useParams());
  const ownLayout = useMatches({
    select: (matches) =>
      matches.some(
        ({ routeId }) =>
          routeId === "/_app/$org/$project/$environment/$service/variables" ||
          routeId === "/_app/$org/$project/$environment/$service/monitor",
      ),
  });
  const header = useResizeObserver<HTMLDivElement>((el) =>
    document.documentElement.style.setProperty(
      "--service-top",
      `${el.offsetHeight}px`,
    ),
  );
  const dragging = useDropTarget(useCanDeploy(ref), (dropped) =>
    openDeploy(ref, { dropped }),
  );
  return (
    <>
      <div ref={header} className="z-10 bg-page md:sticky md:top-(--shell-top)">
        <ServiceBar serviceRef={ref} />
        <ServiceTabs serviceRef={ref} />
      </div>
      {ownLayout ? (
        <Outlet />
      ) : (
        <Page>
          <Outlet />
        </Page>
      )}
      {dragging && <DropOverlay service={ref.service} />}
    </>
  );
}
