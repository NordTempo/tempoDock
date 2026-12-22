import type { ServiceLink } from "../../data/types";

/** A service as the map places it: `data` is a database, which sits last. */
export type MapService = { name: string; front: boolean; data: boolean };

/** A point a line passes, in columns and (fractional) rows. */
export type MapPoint = { column: number; row: number };

/**
 * A line of the map: its service at each end, left to right, and the
 * points between. `link` is its own name, as two services that use each
 * other have a line each.
 */
export type MapLine = {
  link: string;
  from: string;
  to: string;
  points: MapPoint[];
};

export type ServiceMapLayout = {
  places: Map<string, MapPoint>;
  lines: MapLine[];
  rows: number;
};

type Edge = readonly [from: string, to: string, link: string];

/** The edges without the ones that close a circle, those turned around. */
function acyclic(names: readonly string[], edges: readonly Edge[]): Edge[] {
  const state = new Map<string, "open" | "done">();
  const out: Edge[] = [];
  const visit = (name: string) => {
    state.set(name, "open");
    for (const [from, to, link] of edges) {
      if (from !== name) continue;
      out.push(state.get(to) === "open" ? [to, from, link] : [from, to, link]);
      if (!state.has(to)) visit(to);
    }
    state.set(name, "done");
  };
  for (const name of names) if (!state.has(name)) visit(name);
  return out;
}

/** What visitors reach first, then what it calls, databases last. */
function columnsOf(services: readonly MapService[], edges: readonly Edge[]) {
  const callers = (n: string) => edges.filter(([, to]) => to === n);
  const calls = (n: string) => edges.filter(([from]) => from === n);
  const column = new Map<string, number>();
  const depth = (n: string): number => {
    const known = column.get(n);
    if (known !== undefined) return known;
    const d = Math.max(0, ...callers(n).map(([from]) => depth(from) + 1));
    column.set(n, d);
    return d;
  };
  for (const s of services) depth(s.name);
  const last = Math.max(0, ...column.values());
  for (const { name, data } of services)
    if (data && callers(name).length > 0 && calls(name).length === 0)
      column.set(name, last);
  // A worker nobody calls sits beside what it calls, not among the fronts.
  for (const { name, front } of services) {
    const next = calls(name).map(([, to]) => column.get(to) ?? 0);
    if (!front && callers(name).length === 0 && next.length > 0)
      column.set(name, Math.min(...next) - 1);
  }
  const start = Math.min(...column.values());
  return new Map([...column].map(([n, c]) => [n, c - start]));
}

const mean = (ns: readonly number[]) =>
  ns.reduce((sum, n) => sum + n, 0) / ns.length;

type Near = ReadonlyMap<string, readonly string[]>;
type Columns = ReadonlyMap<string, number>;

/** Sorts each column by where its neighbours in the column `step` away are. */
function sweep(columns: string[][], near: Near, column: Columns, step: 1 | -1) {
  const cs = [...columns.keys()];
  for (const c of step === 1 ? cs.reverse() : cs) {
    const beside = new Map(columns[c + step]?.map((n, i) => [n, i]));
    if (beside.size === 0) continue;
    const weight = new Map(
      columns[c]?.map((n, i) => {
        const at = (near.get(n) ?? [])
          .filter((x) => column.get(x) === c + step)
          .map((x) => beside.get(x) ?? 0);
        return [n, at.length > 0 ? mean(at) : i];
      }),
    );
    columns[c]?.sort((a, b) => (weight.get(a) ?? 0) - (weight.get(b) ?? 0));
  }
}

/** Swaps names next to each other while that uncrosses lines; answers how many still cross. */
function uncross(columns: string[][], near: Near, column: Columns) {
  const at = new Map(columns.flatMap((names) => names.map((n, i) => [n, i])));
  const ends = (n: string, c: number) =>
    (near.get(n) ?? [])
      .filter((x) => column.get(x) === c)
      .map((x) => at.get(x) ?? 0);
  /** Lines to column c that cross while a is above b. */
  const crossed = (a: string, b: string, c: number) => {
    const below = ends(b, c);
    return ends(a, c).reduce(
      (sum, x) => sum + below.filter((y) => x > y).length,
      0,
    );
  };
  for (let better = true; better; ) {
    better = false;
    for (const [c, names] of columns.entries())
      for (const i of names.keys()) {
        const [a, b] = [names[i], names[i + 1]];
        if (a === undefined || b === undefined) continue;
        const as = crossed(a, b, c - 1) + crossed(a, b, c + 1);
        if (crossed(b, a, c - 1) + crossed(b, a, c + 1) >= as) continue;
        names.splice(i, 2, b, a);
        at.set(b, i).set(a, i + 1);
        better = true;
      }
  }
  return columns.reduce(
    (sum, names, c) =>
      sum +
      names.reduce(
        (s, a, i) =>
          s + names.slice(i + 1).reduce((t, b) => t + crossed(a, b, c + 1), 0),
        0,
      ),
    0,
  );
}

/**
 * Places an environment's services in columns with few crossing lines. A
 * line past a column gets a row of its own there, so it runs behind no
 * name. The same services and links always give the same map.
 */
export function layoutServices(
  services: readonly MapService[],
  links: readonly Pick<ServiceLink, "from" | "to">[],
): ServiceMapLayout {
  const known = new Set(services.map((s) => s.name));
  const edges = acyclic(
    [...known],
    links.flatMap(({ from, to }): Edge[] =>
      from && known.has(from) && known.has(to)
        ? [[from, to, `${from} ${to}`]]
        : [],
    ),
  );
  const column = columnsOf(services, edges);
  const count = Math.max(0, ...column.values()) + 1;
  const columns: string[][] = Array.from({ length: count }, () => []);
  const near = new Map<string, string[]>();
  const join = (a: string, b: string) => {
    near.set(a, [...(near.get(a) ?? []), b]);
    near.set(b, [...(near.get(b) ?? []), a]);
  };
  for (const { name } of services) columns[column.get(name) ?? 0]?.push(name);
  const chains = edges.map(([from, to, link]) => {
    const chain = [from];
    for (let c = (column.get(from) ?? 0) + 1; c < (column.get(to) ?? 0); c++) {
      const pass = `${link} ${c}`;
      column.set(pass, c);
      columns[c]?.unshift(pass);
      chain.push(pass);
    }
    chain.push(to);
    chain.slice(1).forEach((n, i) => {
      join(chain[i] ?? from, n);
    });
    return { link, from, to, chain };
  });

  let best = Number.POSITIVE_INFINITY;
  let order = columns;
  // Where a search starts decides where it ends, so it starts from a few
  // orders: as given, that upside down, and following the lines.
  const followed = new Set<string>();
  const follow = (n: string) => {
    if (followed.has(n)) return;
    followed.add(n);
    near.get(n)?.forEach(follow);
  };
  columns.flat().forEach(follow);
  const starts = [
    columns,
    columns.map((names) => names.toReversed()),
    columns.map((_, c) => [...followed].filter((n) => column.get(n) === c)),
  ];
  for (const [start, first] of starts.flatMap((s) => [
    [s, 0] as const,
    [s, 1] as const,
  ])) {
    const swept = start.map((names) => [...names]);
    for (let round = 0; round < 12 && best > 0; round++) {
      sweep(swept, near, column, round % 2 === first ? -1 : 1);
      const tried = swept.map((names) => [...names]);
      const now = uncross(tried, near, column);
      if (now < best) {
        best = now;
        order = tried;
      }
    }
  }

  // Pull each name level with its neighbours, a row apart from the next.
  const row = new Map(order.flatMap((names) => names.map((n, i) => [n, i])));
  for (let round = 0; round < 24; round++) {
    for (const names of round % 2 ? [...order].reverse() : order) {
      const want = names.map((n) => {
        const at = (near.get(n) ?? []).map((x) => row.get(x) ?? 0);
        return at.length > 0 ? mean(at) : (row.get(n) ?? 0);
      });
      const down: number[] = [];
      for (const w of want) down.push(Math.max(w, (down.at(-1) ?? -1e9) + 1));
      const up: number[] = [];
      for (const w of want.toReversed())
        up.unshift(Math.min(w, (up[0] ?? 1e9) - 1));
      names.forEach((n, i) => {
        row.set(n, mean([down[i] ?? 0, up[i] ?? 0]));
      });
    }
  }
  const lowest = Math.min(...row.values());
  const point = (n: string): MapPoint => ({
    column: column.get(n) ?? 0,
    row: (row.get(n) ?? 0) - lowest,
  });
  return {
    places: new Map(services.map((s) => [s.name, point(s.name)])),
    lines: chains.map(({ link, from, to, chain }) => ({
      link,
      from,
      to,
      points: chain.map(point),
    })),
    rows: row.size > 0 ? Math.max(...row.values()) - lowest + 1 : 0,
  };
}
