import type {
  EnvironmentView,
  ProjectOverview,
  ServiceLink,
  ServiceRef,
  ServiceView,
} from "../../data/types";
import type { Alert } from "../alerts/data";
import {
  layoutServices,
  type MapService,
  type ServiceMapLayout,
} from "./mapLayout.ts";

// What the Projects page shows of each project and in which order; the
// drawing is ./Projects.tsx.

/** A project as the Projects page shows it. */
export type HomeProject = {
  name: string;
  overview: ProjectOverview;
  /** The environment its map shows; undefined for a project without any. */
  environment: EnvironmentView | undefined;
  /**
   * Why it needs someone, in any environment and without the project's own
   * name; empty when all is well.
   */
  needs: string[];
  /** A failing service no alert is about yet, so the Inbox doesn't have it. */
  failing: ServiceRef | undefined;
  /** The services in trouble in `environment`, by name. */
  trouble: ReadonlySet<string>;
  /** Its shortest hostname, the likeliest front door, and the service there. */
  address: { service: string; hostname: string } | undefined;
  deploying: boolean;
  /** Newest release's time, in ms; 0 for a project never deployed. */
  last: number;
};

/** The hostname people reach a service at: its shortest, active ones first. */
const hostnameOf = ({ domains }: ServiceView) => {
  const active = domains.filter((d) => d.status === "active");
  return (active.length ? active : domains)
    .map((d) => d.hostname)
    .sort((a, b) => a.length - b.length)[0];
};

/** How a service is failing, and the kind of alert that reports it. */
export type Failure = { how: string; alert: "crash_loop" | "unhealthy" };

/**
 * A project for the Projects page. `alerts` are its open ones, and
 * `failure` says how a service is failing, if it is: it counts before
 * the alert that reports it opens, whatever else is open.
 */
export function homeProject({
  overview,
  environment,
  alerts,
  failure,
}: {
  overview: ProjectOverview;
  environment: EnvironmentView | undefined;
  alerts: readonly Alert[];
  failure: (s: ServiceView) => Failure | undefined;
}): HomeProject {
  const all = overview.environments.flatMap((e) => e.services);
  const shown = environment?.environment.name;
  const needs = alerts.map((a) =>
    a.title.replace(`${overview.project.name}/`, ""),
  );
  const trouble = new Set(
    alerts.flatMap((a) =>
      a.service && a.environment === shown ? [a.service] : [],
    ),
  );
  let failing: ServiceRef | undefined;
  let last = 0;
  for (const s of all) {
    const at = (s.deploying ?? s.latest_release)?.created_at;
    if (at) last = Math.max(last, Date.parse(at));
    const failed = failure(s);
    if (!failed) continue;
    const { project, environment: where, name: service } = s.service;
    if (where === shown) trouble.add(service);
    const covered = alerts.some(
      (a) =>
        a.kind === failed.alert &&
        a.environment === where &&
        a.service === service,
    );
    if (covered) continue;
    failing ??= { project, environment: where, service };
    needs.push(`${where}/${service}: ${failed.how}`);
  }
  const [address] = (environment?.services ?? [])
    .flatMap((s) => {
      const hostname = hostnameOf(s);
      return hostname ? [{ service: s.service.name, hostname }] : [];
    })
    .sort((a, b) => a.hostname.length - b.hostname.length);
  return {
    name: overview.project.name,
    overview,
    environment,
    needs: [...new Set(needs)],
    failing,
    trouble,
    address,
    deploying: all.some((s) => s.deploying),
    last,
  };
}

/** The orders the Projects page offers, by what its select says. */
export const homeSorts = {
  needs: "Needs you first",
  name: "Name",
  deploy: "Last deploy",
  traffic: "Traffic",
} as const;
export type HomeSort = keyof typeof homeSorts;

const byName = (a: HomeProject, b: HomeProject) => a.name.localeCompare(b.name);

/** Projects in the order picked, ties by name; `requests` is each one's traffic. */
export function sortProjects(
  projects: readonly HomeProject[],
  sort: HomeSort,
  requests: ReadonlyMap<string, number>,
) {
  const weight: Record<HomeSort, (p: HomeProject) => number> = {
    needs: (p) => Number(p.needs.length > 0),
    name: () => 0,
    deploy: (p) => p.last,
    traffic: (p) => requests.get(p.name) ?? 0,
  };
  const of = weight[sort];
  return projects.toSorted((a, b) => of(b) - of(a) || byName(a, b));
}

/** Whether a project, a service of it or one of their addresses has `text`. */
export function matches(p: HomeProject, text: string) {
  const wanted = text.trim().toLowerCase();
  const services = p.overview.environments.flatMap((e) => e.services);
  return [
    p.name,
    ...services.flatMap((s) => [
      s.service.name,
      ...s.domains.map((d) => d.hostname),
    ]),
  ].some((t) => t.toLowerCase().includes(wanted));
}

type Link = Pick<ServiceLink, "from" | "to">;

/** The most services a project shows by name. */
const drawn = 3;

/**
 * What a map draws of a project: `site` is the service at its address and
 * `trouble` the services that need a look.
 */
export type Drawn = {
  services: readonly MapService[];
  links: readonly Link[];
  trouble: ReadonlySet<string>;
  site: string | undefined;
};

/** Visitors' services first, the site before the others, databases last. */
const frontToBack = ({ services, site }: Drawn) => {
  const weight = (s: MapService) =>
    s.name === site ? 0 : s.front ? 1 : s.data ? 3 : 2;
  return services.toSorted((a, b) => weight(a) - weight(b));
};

/** Those in trouble first, the others front to back. */
const foremost = (d: Drawn) =>
  frontToBack(d).sort(
    (a, b) => Number(d.trouble.has(b.name)) - Number(d.trouble.has(a.name)),
  );

const linked = (links: readonly Link[], a: string, b: string) =>
  links.some(
    (l) => (l.from === a && l.to === b) || (l.from === b && l.to === a),
  );

/**
 * A project's map on its card: up to three services as layoutServices
 * places them. Past three it is three of them in the first column and
 * `more`, the count of the rest, in the middle of the second, with a line
 * from each that uses or is used by one of the rest.
 */
export function smallMap(d: Drawn): { layout: ServiceMapLayout; more: number } {
  const { services, links } = d;
  if (services.length <= drawn)
    return { layout: layoutServices(frontToBack(d), links), more: 0 };
  const order = foremost(d);
  const shown = order.slice(0, drawn);
  const rest = order.slice(drawn);
  return {
    more: rest.length,
    layout: {
      places: new Map(shown.map((s, row) => [s.name, { column: 0, row }])),
      rows: drawn,
      lines: shown.flatMap(({ name }, row) =>
        rest.some((r) => linked(links, name, r.name))
          ? [
              {
                link: `${name} more`,
                from: name,
                to: "",
                points: [
                  { column: 0, row },
                  { column: 1, row: (drawn - 1) / 2 },
                ],
              },
            ]
          : [],
      ),
    },
  };
}

/** Every order of `names`. */
const orders = (names: readonly string[]): string[][] =>
  names.length < 2
    ? [[...names]]
    : names.flatMap((n) =>
        orders(names.filter((x) => x !== n)).map((rest) => [n, ...rest]),
      );

/**
 * A project's services on one line, each saying whether a line joins it to
 * the one before; the first is joined to the address when it answers there.
 * Up to three stand so that the most links show, callers first; past three
 * it is two of them and how many `more`.
 */
export function chain(d: Drawn): {
  names: { name: string; joined: boolean }[];
  more: number;
} {
  const { services, links, site } = d;
  const folds = services.length > drawn;
  let names = foremost(d)
    .slice(0, drawn - 1)
    .map((s) => s.name);
  if (!folds) {
    const inOrder = frontToBack(d);
    const { places } = layoutServices(inOrder, links);
    const column = (n: string) => places.get(n)?.column ?? 0;
    const joints = (order: readonly string[]) =>
      order.filter((n, i) => {
        const before = order[i - 1];
        return before ? linked(links, before, n) : n === site;
      }).length;
    const inColumns = inOrder
      .map((s) => s.name)
      .sort((a, b) => column(a) - column(b));
    names = orders(inColumns).reduce((best, order) =>
      joints(order) > joints(best) ? order : best,
    );
  }
  return {
    more: folds ? services.length - names.length : 0,
    names: names.map((name, i) => {
      const before = names[i - 1];
      return {
        name,
        joined: before ? !folds && linked(links, before, name) : name === site,
      };
    }),
  };
}
