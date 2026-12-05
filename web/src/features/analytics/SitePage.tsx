import { useSuspenseQuery } from "@tanstack/react-query";
import { Link, Outlet, useMatch, useNavigate } from "@tanstack/react-router";
import { createContext, useContext, useState } from "react";
import { canDeploy, useSession } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { Page, PageBar } from "../../ui/kit";
import { DatePicker } from "./DatePicker";
import {
  type AnalyticsChange,
  type AnalyticsRow,
  applyChange,
  type CompareTo,
  type Filter,
  type PickedRange,
  parseFilter,
  type Site,
  type StatsRange,
  siteRange,
  sitesQuery,
} from "./data";
import type { AnalyticsSearch } from "./loaders";
import { resolveRange } from "./ranges";
import { SiteBar, SiteFacts, useChecklist } from "./SiteBar";

// A site's page in the Analytics area (ADR 0059, layout C): its name and
// project in the header bar with what it counts and the range, its views
// down a side menu (the page's only left column), the filters they share
// above the view. Settings is a view too, without the range.
// The views read the site, range and filters from useSiteView.

/** A site's views, down the side menu. */
const views = [
  ["Overview", "/$org/analytics/$project/$site"],
  ["Globe", "/$org/analytics/$project/$site/globe"],
  ["Sessions", "/$org/analytics/$project/$site/sessions"],
  ["Journeys", "/$org/analytics/$project/$site/journeys"],
  ["Pages", "/$org/analytics/$project/$site/pages"],
  ["Events", "/$org/analytics/$project/$site/events"],
  ["Users", "/$org/analytics/$project/$site/users"],
  ["Retention", "/$org/analytics/$project/$site/retention"],
  ["Vitals", "/$org/analytics/$project/$site/vitals"],
  ["Funnels", "/$org/analytics/$project/$site/funnels"],
  ["Replays", "/$org/analytics/$project/$site/replays"],
  ["Bots", "/$org/analytics/$project/$site/bots"],
  ["Settings", "/$org/analytics/$project/$site/settings"],
] as const;

type SiteView = {
  project: string;
  site: Site;
  /** The range as views query it; the URL may name a calendar range. */
  range: StatsRange;
  /** What the overview is compared with, unless the range before. */
  cmp?: CompareTo;
  filters: Filter[];
  /** May add and remove goals and funnels (deploy in its environment). */
  canEdit: boolean;
  onChange: (change: AnalyticsChange) => void;
  /** Filters by a clicked value, keeping its label for the filter's chip. */
  onPick: (dimension: string, row: AnalyticsRow) => void;
};

const SiteContext = createContext<SiteView | null>(null);

/** The site page's site, range and filters, for its views. */
export function useSiteView() {
  const view = useContext(SiteContext);
  if (!view) throw new Error("useSiteView outside a site page");
  return view;
}

export function SitePage({
  project,
  name,
  search,
}: {
  project: string;
  name: string;
  search: AnalyticsSearch;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const session = useSession();
  const site = useSuspenseQuery({
    ...sitesQuery(project),
    select: (all) => all.find((s) => s.name === name),
  }).data;
  const [labels, setLabels] = useState<Record<string, string>>({});
  const checklist = useChecklist(project, name);
  // Settings has no range or filters: no bar above it.
  const onSettings = !!useMatch({
    from: "/_app/$org/analytics/$project/$site/settings",
    shouldThrow: false,
  });
  if (!site) {
    return (
      <Page>
        <p className="text-mut">
          No site {name} in project {project}.{" "}
          <Link to="/$org/analytics" params={{ org }}>
            All sites
          </Link>
        </p>
      </Page>
    );
  }
  const picked: PickedRange = search.range ?? siteRange.get();
  const range = resolveRange(picked, site.created_at);
  const filters = (search.f ?? []).flatMap((f) => parseFilter(f) ?? []);
  const onChange = (change: AnalyticsChange) => {
    // The view's own search (a vital, a funnel) stays.
    // A range of its own is the link's; the named one picked stays.
    if (change.range && !change.range.includes(".."))
      siteRange.set(change.range);
    const { range, cmp, f } = applyChange(search, change);
    navigate({
      to: ".",
      search: (s) => ({ ...s, range, cmp, f }),
      replace: true,
    });
  };
  const view: SiteView = {
    project,
    site,
    range,
    cmp: search.cmp,
    filters,
    canEdit: canDeploy(session, { project, environment: site.environment }),
    onChange,
    onPick: (dimension, row) => {
      if (row.label)
        setLabels((l) => ({
          ...l,
          [`${dimension}:${row.value}`]: row.label ?? "",
        }));
      onChange({
        filters: [
          ...filters.filter((f) => f.dimension !== dimension),
          { dimension, op: "is", value: row.value },
        ],
      });
    },
  };
  // Switching view keeps the range and filters.
  const kept = { range: search.range, cmp: search.cmp, f: search.f };
  return (
    <>
      <PageBar
        parent={
          <Link to="/$org/analytics" params={{ org }} className="hover:text-fg">
            Analytics
          </Link>
        }
        title={<span className="font-mono">{site.name}</span>}
        after={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1 pt-1">
            <SiteFacts
              project={project}
              site={site}
              checklist={onSettings ? undefined : checklist}
            />
          </span>
        }
        actions={
          !onSettings && (
            <DatePicker
              project={project}
              site={site}
              value={picked}
              resolved={range}
              cmp={search.cmp}
              onChange={onChange}
            />
          )
        }
      />
      <div className="flex flex-1">
        <nav
          aria-label="Site"
          className="hidden w-[150px] flex-none border-r border-line px-2 py-4 sm:block"
        >
          <div className="sticky top-[calc(var(--shell-top)+80px)] flex flex-col gap-px">
            {views.map(([label, to]) => (
              <Link
                key={to}
                to={to}
                params={{ org, project, site: site.name }}
                search={kept}
                activeOptions={{
                  exact: to === views[0][1],
                  includeSearch: false,
                }}
                className="flex min-h-[28px] items-center gap-2 rounded-ctl px-2 py-1 text-mut hover:text-fg aria-[current=page]:bg-sel aria-[current=page]:text-fg"
              >
                {label}
              </Link>
            ))}
          </div>
        </nav>
        <Page>
          <nav
            aria-label="Site"
            className="-mx-4 flex gap-3 overflow-x-auto whitespace-nowrap px-4 text-sm sm:hidden"
          >
            {views.map(([label, to]) => (
              <Link
                key={to}
                to={to}
                params={{ org, project, site: site.name }}
                search={kept}
                activeOptions={{
                  exact: to === views[0][1],
                  includeSearch: false,
                }}
                className="shrink-0 text-mut aria-[current=page]:text-fg"
              >
                {label}
              </Link>
            ))}
          </nav>
          {!onSettings && (
            <SiteBar
              project={project}
              checklist={checklist}
              site={site}
              picked={picked}
              range={range}
              cmp={search.cmp}
              filters={filters}
              labels={labels}
              onDates={onChange}
              onFilters={(f) => onChange({ filters: f })}
            />
          )}
          <SiteContext.Provider value={view}>
            <Outlet />
          </SiteContext.Provider>
        </Page>
      </div>
    </>
  );
}
