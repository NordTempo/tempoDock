import type {
  ConnectedDatabase,
  Domain,
  ServiceLink,
  ServiceView,
} from "../../data/types";

/** Pixels from one row of the drawing to the next. */
export const rowHeight = 34;

/** Rows a side has at most; past that the last one is a count. */
export const mostRows = 8;

/** Services the sentence on shared variables names before it counts. */
const mostShared = 3;

/**
 * A row beside a service: another one, or a shared database, with the
 * variables between them, a domain, or the count of the rest.
 */
export type Around =
  | {
      kind: "service";
      key: string;
      service: ServiceView;
      variables: readonly string[];
    }
  | {
      kind: "database";
      key: string;
      database: ConnectedDatabase;
      variables: readonly string[];
    }
  | { kind: "domain"; key: string; domain: Domain }
  | { kind: "more"; key: string };

/**
 * One side of the drawing. `more` is what it leaves out: how many, and
 * whether they are all domains.
 */
export type Side = {
  rows: Around[];
  more: { count: number; domains: boolean };
};

/** Domains, then services; without room for all, domains make way first. */
function side(domains: readonly Around[], services: readonly Around[]): Side {
  const all = [...domains, ...services];
  if (all.length <= mostRows)
    return { rows: all, more: { count: 0, domains: false } };
  const room = mostRows - 1;
  const kept = services.slice(0, domains.length > 0 ? room - 1 : room);
  const rows = [...domains.slice(0, room - kept.length), ...kept];
  return {
    rows: [...rows, { kind: "more", key: "more" }],
    more: {
      count: all.length - rows.length,
      domains: kept.length === services.length,
    },
  };
}

/**
 * What is around a service: its domains and the services that use it on
 * the left, the ones it uses on the right, and a sentence on what shared
 * variables point at, which no line can start from.
 */
export function around(
  view: Pick<ServiceView, "service" | "domains">,
  services: readonly ServiceView[],
  links: readonly ServiceLink[],
  databases: readonly ConnectedDatabase[] = [],
): { left: Side; right: Side; shared: string } {
  const { name } = view.service;
  const beside = (end: "from" | "to") =>
    links.flatMap((l): Around[] => {
      const other = end === "from" ? l.from : l.to;
      if ((end === "from" ? l.to : l.from) !== name) return [];
      const variables = l.variables ?? [];
      const service = services.find((s) => s.service.name === other);
      if (service)
        return [
          { kind: "service", key: `service ${other}`, service, variables },
        ];
      const database = databases.find((d) => d.name === other);
      return database
        ? [{ kind: "database", key: `database ${other}`, database, variables }]
        : [];
    });
  const shared = links
    .filter((l) => !l.from)
    .map((l) => `${l.to} (${(l.variables ?? []).join(", ")})`);
  const rest = shared.length - mostShared;
  return {
    left: side(
      view.domains.map((domain) => ({
        kind: "domain",
        key: `domain ${domain.hostname}`,
        domain,
      })),
      beside("from"),
    ),
    right: side([], beside("to")),
    shared:
      shared.length > 0
        ? `Shared variables point at ${shared.slice(0, mostShared).join(", ")}${rest > 0 ? ` and ${rest} more` : ""}.`
        : "",
  };
}

/**
 * The paths that join `from` rows on the left to `to` on the right, in a
 * box 100 wide and `rows` high; the side with fewer rows sits in its
 * middle. They end on the pixel the rows' level lines are on.
 */
export function curves(from: number, to: number, rows: number) {
  const y = (row: number, of: number) =>
    ((rows - of) / 2 + row + 0.5) * rowHeight - 0.5;
  return Array.from({ length: from }, (_, i) =>
    Array.from({ length: to }, (_, j) => {
      const [a, b] = [y(i, from), y(j, to)];
      return `M0 ${a}C50 ${a} 50 ${b} 100 ${b}`;
    }),
  ).flat();
}
