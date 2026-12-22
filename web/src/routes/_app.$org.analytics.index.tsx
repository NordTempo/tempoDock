import { useSuspenseQuery } from "@tanstack/react-query";
import {
  createFileRoute,
  Link,
  retainSearchParams,
  useNavigate,
} from "@tanstack/react-router";
import { serviceRef, useProjects, useProjectTree } from "../data/queries";
import {
  type OrgSitesRange,
  orgSitesQuery,
  orgSitesRanges,
  sitesRange,
} from "../features/analytics/loaders";
import {
  SiteRows,
  SiteTiles,
  useSiteView,
  ViewSwitch,
} from "../features/analytics/SiteList";
import { RangeSwitch } from "../features/stats/parts";
import { useOrg } from "../shell/location";
import { ProjectPicker, projectSearch } from "../shell/scope";
import { Page, PageBar, Panel, SectionHead } from "../ui/kit";

// The Analytics area (ADR 0059, layout C): the organization's sites with
// their visitors and page views over a range (?range=, else the one last
// chosen on this browser, else 24h), as rows by project or as tiles. A
// site opens its page on the same range. Projects that count
// nothing yet are listed too, with the way to turn analytics on: a
// domain's switch on its service's Domains tab.
export const Route = createFileRoute("/_app/$org/analytics/")({
  validateSearch: (
    s: Record<string, unknown>,
  ): { project?: string; range?: OrgSitesRange } => ({
    ...projectSearch(s),
    range: orgSitesRanges.includes(s.range as OrgSitesRange)
      ? (s.range as OrgSitesRange)
      : undefined,
  }),
  search: { middlewares: [retainSearchParams(["project"])] },
  loaderDeps: ({ search: { range } }) => ({
    range: range ?? sitesRange.get(),
  }),
  loader: ({ context: { queryClient }, deps: { range } }) =>
    queryClient.ensureQueryData(orgSitesQuery(range)),
  component: Sites,
});

function Sites() {
  const { project, range = sitesRange.get() } = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const [view, setView] = useSiteView();
  const sites = useSuspenseQuery(orgSitesQuery(range)).data.filter(
    (s) => !project || s.project === project,
  );
  return (
    <>
      <PageBar
        title="Analytics"
        actions={
          <>
            <ProjectPicker to="/$org/analytics" project={project} />
            {sites.length > 0 && (
              <>
                <RangeSwitch
                  value={range}
                  options={orgSitesRanges}
                  onChange={(r) => {
                    sitesRange.set(r);
                    navigate({ search: { project, range: r } });
                  }}
                />
                <ViewSwitch value={view} onChange={setView} />
              </>
            )}
          </>
        }
      />
      <Page>
        {sites.length === 0 ? (
          <p className="text-mut">
            No site {project && `in ${project} `}counts visits yet. Turn
            counting on for a service in its Settings › Analytics, or with{" "}
            <code className="font-mono text-fg">
              dock analytics enable -s &lt;service&gt;
            </code>
            .
          </p>
        ) : view === "tiles" ? (
          <SiteTiles sites={sites} range={range} />
        ) : (
          <SiteRows sites={sites} range={range} />
        )}
        <WithoutAnalytics
          project={project}
          counted={new Set(sites.map((s) => s.project))}
        />
      </Page>
    </>
  );
}

function WithoutAnalytics({
  project,
  counted,
}: {
  project: string | undefined;
  counted: Set<string>;
}) {
  const org = useOrg();
  const overviews = new Map(
    useProjectTree().map((o) => [o.project.name, o.environments ?? []]),
  );
  const off = useProjects().filter(
    (p) => !counted.has(p.name) && (!project || p.name === project),
  );
  if (off.length === 0) return null;
  return (
    <section aria-labelledby="off">
      <SectionHead id="off">Without analytics</SectionHead>
      <Panel>
        <table>
          <tbody>
            {off.map((p) => {
              const services = (overviews.get(p.name) ?? []).flatMap(
                (e) => e.services ?? [],
              );
              const withDomain =
                services.find((s) =>
                  s.domains?.some(
                    (d) => d.verified && !d.redirect_to && !d.generated,
                  ),
                ) ??
                services.find((s) =>
                  s.domains?.some((d) => d.verified && !d.redirect_to),
                ) ??
                services.find((s) => s.domains?.some((d) => !d.generated)) ??
                services.find((s) => s.domains?.length);
              return (
                <tr key={p.id}>
                  <td className="w-[45%]">{p.name}</td>
                  <td className="text-mut">Off</td>
                  <td className="text-right">
                    {withDomain ? (
                      <Link
                        to="/$org/$project/$environment/$service/settings"
                        params={{ org, ...serviceRef(withDomain.service) }}
                        hash="analytics"
                        className="btn sm"
                        title={`Opens Settings › Analytics of ${withDomain.service.name}, ${p.name}'s service with a domain; turn counting on there`}
                      >
                        Turn on for {p.name}
                      </Link>
                    ) : (
                      <span className="text-xs text-mut">
                        Needs a domain first:{" "}
                        <Link
                          to="/$org/$project"
                          params={{ org, project: p.name }}
                          className="underline underline-offset-3"
                        >
                          open {p.name}
                        </Link>
                      </span>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </Panel>
    </section>
  );
}
