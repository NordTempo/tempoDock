import { useSuspenseQuery } from "@tanstack/react-query";
import {
  createFileRoute,
  Navigate,
  notFound,
  Outlet,
  redirect,
  useLocation,
  useMatches,
} from "@tanstack/react-router";
import {
  findService,
  queries,
  renamedTo,
  servicePath,
  useCanDeploy,
} from "../data/queries";
import type { ServiceRef } from "../data/types";
import {
  DropOverlay,
  openDeploy,
  useDropTarget,
} from "../features/deploy/start";
import { ServiceBar } from "../features/service/ServiceBar";
import { RoutePending } from "../shell/Shell";
import { useResizeObserver } from "../ui/hooks";
import { Page } from "../ui/kit";

// Service layout: its bar stays put while its pages swap below.
// Addressed by name, like the API: /shop/production/api.
export const Route = createFileRoute(
  "/_app/$org/$project/$environment/$service",
)({
  loader: async ({ context: { queryClient }, params, location }) => {
    const overview = await queryClient.ensureQueryData(
      queries.overview(params.project),
    );
    const renamed = renamedTo(overview, params);
    if (renamed)
      throw redirect({
        to: renamedPath(location.pathname, renamed),
        search: true,
        replace: true,
      });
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

/** The path of the same page of a service under its new name. */
function renamedPath(pathname: string, name: string) {
  const path = pathname.split("/");
  path[4] = name;
  return path.join("/");
}

function ServiceLayout() {
  const params = Route.useParams();
  const ref = servicePath(params);
  const renamed = useSuspenseQuery({
    ...queries.overview(ref.project),
    select: (o) => renamedTo(o, ref),
  }).data;
  const { pathname } = useLocation();
  return renamed ? (
    <Navigate to={renamedPath(pathname, renamed)} search replace />
  ) : (
    <ServicePages serviceRef={ref} />
  );
}

function ServicePages({ serviceRef: ref }: { serviceRef: ServiceRef }) {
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
