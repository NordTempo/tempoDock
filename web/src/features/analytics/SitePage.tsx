import { useSuspenseQuery } from "@tanstack/react-query";
import {
  Link,
  Outlet,
  useLocation,
  useMatch,
  useNavigate,
} from "@tanstack/react-router";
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

/** Scrolls a strip of links sideways so the current one shows. */
function showCurrent(strip: HTMLElement | null) {
  const current = strip?.querySelector("[aria-current=page]");
  if (!strip || !current) return;
  const at = current.getBoundingClientRect();
  strip.scrollLeft += at.left - (strip.clientWidth - at.width) / 2;
}

type SiteView = {
  project: string;
  site: Site;
  range: StatsRange;
  cmp?: CompareTo;
  filters: Filter[];
  canEdit: boolean;
  onChange: (change: AnalyticsChange) => void;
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
  const path = useLocation({ select: (l) => l.pathname });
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
      <div className="mx-auto flex w-full max-w-page flex-1">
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
            key={path}
            ref={showCurrent}
            aria-label="Site"
            className="-mx-4 -mt-3 flex gap-4 overflow-x-auto border-b border-line px-4 whitespace-nowrap sm:hidden"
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
                className="flex min-h-10 shrink-0 items-center border-b-2 border-transparent text-mut aria-[current=page]:border-fg aria-[current=page]:text-fg"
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
