import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useMemo, useState } from "react";
import { queries, serviceRef } from "../../data/queries";
import type { ServiceLink, ServiceView } from "../../data/types";
import { useOrg } from "../../shell/location";
import { useResizeObserver } from "../../ui/hooks";
import { serviceState } from "../../ui/status";
import type { HomeProject } from "./homeData";
import {
  MapDrawing,
  mapWidth,
  ServiceName,
  serviceLinkClass,
  textWidth,
  toMapService,
  widthOf,
} from "./MapDrawing";
import { layoutServices } from "./mapLayout";

const none: ServiceLink[] = [];

/** More services than this don't read as a small map. */
const smallHolds = 7;
const named = 3;
const row = 34;
const leastGap = 28;

/**
 * Every project as a small map of its production services (else its last
 * environment's), with the one thing that needs someone beside its name.
 */
export function ProjectMaps({ projects }: { projects: HomeProject[] }) {
  return (
    <div className="grid grid-cols-[repeat(auto-fill,minmax(min(320px,100%),1fr))] gap-x-10">
      {projects.map((p) => (
        <Project key={p.overview.project.id} project={p} />
      ))}
    </div>
  );
}

function Project({ project: p }: { project: HomeProject }) {
  const org = useOrg();
  const project = p.overview.project.name;
  return (
    <section
      aria-label={project}
      className="min-w-0 border-t border-line pt-3.5 pb-6"
    >
      <div className="mb-3 flex items-baseline gap-4">
        <Link
          to="/$org/$project"
          params={{ org, project }}
          className="truncate text-md font-semibold no-underline hover:underline"
        >
          {project}
        </Link>
        <span className="ml-auto min-w-0 truncate text-xs">
          <Note project={p} />
        </span>
      </div>
      {p.environment ? (
        <SmallMap
          project={project}
          environment={p.environment}
          services={p.services}
        />
      ) : (
        <p className="text-mut">No environments yet</p>
      )}
    </section>
  );
}

/** What needs someone most: an alert, a deploy in flight, or waiting changes. */
function Note({ project: p }: { project: HomeProject }) {
  const org = useOrg();
  const project = p.overview.project.name;
  const alert =
    p.alerts.find((a) => a.severity === "critical") ?? p.alerts.at(0);
  if (alert)
    return (
      <Link
        to="/$org/inbox"
        params={{ org }}
        search={alert.target?.request ? { request: alert.target.request } : {}}
        title={p.alerts.map((a) => a.title).join("\n")}
        className={alert.severity === "critical" ? "text-fail" : "text-warn"}
      >
        {p.alerts.length > 1
          ? `${p.alerts.length} need you`
          : alert.title.replace(/^Access request #\d+: /, "")}
      </Link>
    );
  if (p.deploying) return <span className="text-prog">deploying</span>;
  if (!p.staged) return null;
  const { environment, count } = p.staged;
  return (
    <Link
      to="/$org/$project/$environment"
      params={{ org, project, environment }}
      title={`In ${environment}`}
      className="text-warn"
    >
      {count} to apply
    </Link>
  );
}

function SmallMap({
  project,
  environment,
  services,
}: {
  project: string;
  environment: string;
  services: readonly ServiceView[];
}) {
  const { data = none } = useQuery(
    queries.serviceLinks({ project, environment }),
  );
  const links = useMemo(() => data.filter((l) => l.from), [data]);
  const small = services.length <= smallHolds;
  const layout = useMemo(
    () =>
      small ? layoutServices(services.map(toMapService), links) : undefined,
    [small, services, links],
  );
  const [width, setWidth] = useState(0);
  const box = useResizeObserver<HTMLDivElement>((el) =>
    setWidth(el.clientWidth),
  );
  const fits = layout && mapWidth(services, layout, leastGap) <= width;
  return (
    <div ref={box}>
      {services.length === 0 ? (
        <p className="text-mut">No services yet</p>
      ) : width === 0 ? null : fits ? (
        <MapDrawing
          services={services}
          links={links}
          layout={layout}
          width={width}
          gap={[leastGap, 130]}
          row={row}
        />
      ) : (
        <Brief
          project={project}
          environment={environment}
          services={services}
          links={links}
          width={width}
        />
      )}
    </div>
  );
}

/** What someone looks for first: trouble, then sites with a domain, then what calls others. */
const weight = (s: ServiceView, links: readonly ServiceLink[]) => {
  const { tone } = serviceState(s);
  if (tone === "fail") return 0;
  if (tone === "warn" || tone === "prog") return 1;
  if (s.domains.length > 0) return 2;
  return links.some((l) => l.from === s.service.name) ? 3 : 4;
};

/**
 * A project too big for a small map: three services and how many more,
 * with a line from each of the three that uses others.
 */
function Brief({
  project,
  environment,
  services,
  links,
  width,
}: {
  project: string;
  environment: string;
  services: readonly ServiceView[];
  links: readonly ServiceLink[];
  width: number;
}) {
  const org = useOrg();
  const shown = [...services]
    .sort((a, b) => weight(a, links) - weight(b, links))
    .slice(0, named);
  const more = services.length - shown.length;
  const rest = `${more} more`;
  const height = shown.length * row;
  const end = width - textWidth(rest, 15) - 10;
  const lines =
    more > 0
      ? shown.flatMap((s, i) => {
          const start = widthOf(s);
          const y = i * row + row / 2;
          const mid = (start + end) / 2;
          return start < end && links.some((l) => l.from === s.service.name)
            ? [
                `M${start} ${y}C${mid} ${y} ${mid} ${height / 2} ${end} ${height / 2}`,
              ]
            : [];
        })
      : [];
  return (
    <div className="relative flex items-center justify-between">
      <svg
        aria-hidden="true"
        width={width}
        height={height}
        className="pointer-events-none absolute inset-0 fill-none stroke-field"
      >
        {lines.map((d) => (
          <path key={d} d={d} />
        ))}
      </svg>
      <ul className="min-w-0">
        {shown.map((s) => (
          <li key={s.service.id} className="flex" style={{ height: row }}>
            <Link
              to="/$org/$project/$environment/$service"
              params={{ org, ...serviceRef(s.service) }}
              title={serviceState(s).label}
              className={serviceLinkClass(s)}
            >
              <ServiceName service={s} links={links} />
            </Link>
          </li>
        ))}
      </ul>
      {more > 0 && (
        <Link
          to="/$org/$project/$environment"
          params={{ org, project, environment }}
          className="block shrink-0 text-mut hover:text-fg"
        >
          {rest}
        </Link>
      )}
    </div>
  );
}
