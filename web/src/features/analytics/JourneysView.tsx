import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { useOrg } from "../../shell/location";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { Act, ErrorText, Panel } from "../../ui/kit";
import { shellQuote } from "../../ui/shellQuote";
import {
  type AnalyticsSearch,
  type Filter,
  filterParam,
  type Journey,
  type StatsRange,
  siteJourneysQuery,
  useAddFunnel,
} from "./data";
import { count } from "./parts";

// The paths a site's visitors took (ADR 0120): its sessions' first page
// views as columns, step by step, the flows between them drawn to scale,
// and the most common paths beside, each one a click from its sessions
// or a funnel.

/** Pages a column shows before the rest join "Other pages". */
const shownPages = 8;
const other = "Other pages";
const left = "Left";

export function JourneysView({
  project,
  site,
  range,
  filters,
  steps,
  onSteps,
  canEdit,
  kept,
}: {
  project: string;
  site: string;
  range: StatsRange;
  filters: Filter[];
  steps: number;
  onSteps: (steps: number) => void;
  canEdit: boolean;
  /** The shared search, kept when a path opens its sessions. */
  kept: AnalyticsSearch;
}) {
  const { data, error, refetch } = useQuery(
    siteJourneysQuery(project, site, range, filters, steps),
  );
  if (error) return <ErrorBlock error={error} onRetry={() => refetch()} />;
  const journeys = data?.journeys ?? [];
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center gap-3 text-xs">
        <span className="seg">
          {[2, 3, 4, 5].map((n) => (
            <button
              key={n}
              type="button"
              aria-pressed={n === steps}
              onClick={() => onSteps(n)}
            >
              {n} steps
            </button>
          ))}
        </span>
        {data && (
          <span className="text-mut">
            {count(data.sessions)} sessions' first {steps} pages
          </span>
        )}
      </div>
      {data && !data.store_online && (
        <p className="text-warn-text">{data.store_error}</p>
      )}
      {!data && <p className="text-mut">Loading…</p>}
      {data && journeys.length === 0 && data.store_online && (
        <p className="text-mut">No page views in this range.</p>
      )}
      {journeys.length > 0 && (
        <div className="grid gap-4 lg:grid-cols-[minmax(0,1.6fr)_minmax(0,1fr)]">
          <Panel className="overflow-x-auto p-3">
            <Sankey journeys={journeys} steps={steps} />
          </Panel>
          <Panel className="p-3">
            <h2 className="mb-2 font-semibold">Common paths</h2>
            <Paths
              journeys={journeys}
              project={project}
              site={site}
              canEdit={canEdit}
              kept={kept}
            />
          </Panel>
        </div>
      )}
    </div>
  );
}

type Node = { step: number; page: string; n: number; y: number; h: number };

/**
 * The flows between steps: a column per step, a bar per page sized by the
 * sessions there, and a band from each page to the next one or to Left.
 */
function Sankey({ journeys, steps }: { journeys: Journey[]; steps: number }) {
  // Each column's busiest pages by name; the rest join Other pages.
  const totals = Array.from({ length: steps }, () => new Map<string, number>());
  for (const j of journeys)
    for (const [i, p] of (j.pages ?? []).entries())
      totals[i]?.set(p, (totals[i]?.get(p) ?? 0) + j.sessions);
  const kept = totals.map(
    (m) =>
      new Set(
        [...m.entries()]
          .sort((a, b) => b[1] - a[1])
          .slice(0, shownPages)
          .map(([p]) => p),
      ),
  );
  const at = (i: number, p: string) => (kept[i]?.has(p) ? p : other);
  const nodes = new Map<string, Node>();
  const links = new Map<string, number>();
  const add = (i: number, page: string, n: number) => {
    const k = `${i}|${page}`;
    const node = nodes.get(k) ?? { step: i, page, n: 0, y: 0, h: 0 };
    node.n += n;
    nodes.set(k, node);
  };
  for (const j of journeys) {
    const pages = (j.pages ?? []).map((p, i) => at(i, p));
    pages.forEach((p, i) => {
      add(i, p, j.sessions);
      const next = pages[i + 1] ?? (i + 1 < steps ? left : undefined);
      if (!next) return;
      if (next === left) add(i + 1, left, j.sessions);
      const k = `${i}|${p}|${next}`;
      links.set(k, (links.get(k) ?? 0) + j.sessions);
    });
  }
  // Lefts carry nothing on: only the first step's Left would, and a
  // session has a page at step 1.
  const W = 760;
  const H = 400;
  const nw = 10;
  const gap = 10;
  const colX = (i: number) => 4 + (i * (W - 170 - nw)) / Math.max(1, steps - 1);
  const first = [...nodes.values()].filter((n) => n.step === 0);
  const total = first.reduce((a, n) => a + n.n, 0) || 1;
  const scale = (H - gap * (shownPages + 1)) / total;
  for (let i = 0; i < steps; i++) {
    let y = 0;
    [...nodes.values()]
      .filter((n) => n.step === i)
      .sort((a, b) => rank(a.page) - rank(b.page) || b.n - a.n)
      .forEach((n) => {
        n.h = Math.max(3, n.n * scale);
        n.y = y;
        y += n.h + gap;
      });
  }
  const out = new Map<string, number>();
  const into = new Map<string, number>();
  const paths = [...links.entries()]
    .sort((a, b) => b[1] - a[1])
    .flatMap(([k, n]) => {
      const [i, from, to] = k.split("|") as [string, string, string];
      const a = nodes.get(`${i}|${from}`);
      const b = nodes.get(`${Number(i) + 1}|${to}`);
      if (!a || !b) return [];
      const w = n * scale;
      const ka = `${i}|${from}`;
      const kb = `${Number(i) + 1}|${to}`;
      const y0 = a.y + (out.get(ka) ?? 0) + w / 2;
      const y1 = b.y + (into.get(kb) ?? 0) + w / 2;
      out.set(ka, (out.get(ka) ?? 0) + w);
      into.set(kb, (into.get(kb) ?? 0) + w);
      const x0 = colX(a.step) + nw;
      const x1 = colX(b.step);
      const m = (x0 + x1) / 2;
      return [
        {
          k,
          from,
          to,
          n,
          w,
          d: `M${x0},${y0}C${m},${y0} ${m},${y1} ${x1},${y1}`,
        },
      ];
    });
  const height = Math.max(...[...nodes.values()].map((n) => n.y + n.h), 100);
  return (
    <svg
      viewBox={`0 0 ${W} ${height + 22}`}
      className="group block min-w-[560px]"
      role="img"
      aria-label="Paths between pages, step by step"
    >
      {paths.map((p) => (
        <path
          key={p.k}
          d={p.d}
          fill="none"
          stroke={p.to === left ? "var(--color-dash)" : "var(--color-info)"}
          // Hovering a flow dims the others: CSS, no state.
          className={`${p.to === left ? "[stroke-opacity:0.35]" : "[stroke-opacity:0.28]"} group-hover:[stroke-opacity:0.08] hover:![stroke-opacity:0.75]`}
          strokeWidth={Math.max(1, p.w)}
        >
          <title>
            {p.from} → {p.to === left ? "left" : p.to}: {count(p.n)} sessions
          </title>
        </path>
      ))}
      {[...nodes.values()].map((n) => (
        <g key={`${n.step}|${n.page}`}>
          <rect
            x={colX(n.step)}
            y={n.y}
            width={nw}
            height={n.h}
            rx={2}
            fill={n.page === left ? "var(--color-off)" : "var(--color-info)"}
          />
          {n.h > 11 && (
            <text
              x={colX(n.step) + nw + 6}
              y={n.y + Math.min(n.h / 2, 10) + 4}
              fontSize={12}
              className={`font-mono ${n.page === left || n.page === other ? "fill-mut" : "fill-sec"}`}
            >
              {short(n.page)} <tspan className="fill-mut">{count(n.n)}</tspan>
            </text>
          )}
        </g>
      ))}
      {Array.from({ length: steps }, (_, i) => (
        <text
          // Steps are positions.
          key={i}
          x={colX(i)}
          y={height + 16}
          fontSize={11}
          className="fill-mut"
        >
          Step {i + 1}
        </text>
      ))}
    </svg>
  );
}

/** Pages first, then Other pages, then Left. */
const rank = (page: string) => (page === left ? 2 : page === other ? 1 : 0);

/** A page short enough for its column. */
const short = (p: string) => (p.length > 22 ? `${p.slice(0, 21)}…` : p);

/** The most common paths of more than one page, each with its actions. */
function Paths({
  journeys,
  project,
  site,
  canEdit,
  kept,
}: {
  journeys: Journey[];
  project: string;
  site: string;
  canEdit: boolean;
  kept: AnalyticsSearch;
}) {
  const org = useOrg();
  const navigate = useNavigate();
  const add = useAddFunnel();
  const paths = journeys.filter((j) => (j.pages ?? []).length > 1).slice(0, 12);
  if (paths.length === 0)
    return <p className="text-mut">No session went past its first page.</p>;
  return (
    <div className="flex flex-col text-xs">
      {paths.map((j) => {
        const pages = j.pages ?? [];
        const entry = pages[0] ?? "";
        const name = funnelName(pages);
        return (
          <div
            key={pages.join("\u0000")}
            className="group flex items-center gap-2 border-b border-soft py-1.5"
          >
            <span className="min-w-0 flex-1 truncate font-mono">
              {pages.map((p, i) => (
                <span key={`${i}${p}`}>
                  {i > 0 && <span className="text-mut"> → </span>}
                  {p}
                </span>
              ))}
            </span>
            <span className="tabular-nums">{count(j.sessions)}</span>
            <span className="flex items-center gap-2 text-mut">
              <Link
                to="/$org/analytics/$project/$site/sessions"
                params={{ org, project, site }}
                search={{
                  ...kept,
                  f: [
                    ...(kept.f ?? []).filter(
                      (f) => !f.startsWith("entry_page:"),
                    ),
                    filterParam({
                      dimension: "entry_page",
                      op: "is",
                      value: entry,
                    }),
                  ],
                }}
                className="btn sm"
              >
                Sessions
              </Link>
              {canEdit && (
                <Act
                  small
                  cli={`dock analytics funnels add ${shellQuote(site)} ${shellQuote(name)} ${pages.map((p) => shellQuote(`page:${p}`)).join(" ")} --org ${shellQuote(org)} -p ${shellQuote(project)}`}
                  disabled={add.isPending}
                  title={`Add a funnel named "${name}" with these pages as its steps`}
                  onClick={() =>
                    add.mutate(
                      {
                        project,
                        site,
                        funnel: {
                          name,
                          steps: pages.map((p) => ({ kind: "page", match: p })),
                        },
                      },
                      {
                        onSuccess: () =>
                          navigate({
                            to: "/$org/analytics/$project/$site/funnels",
                            params: { org, project, site },
                            search: { ...kept, funnel: name },
                          }),
                      },
                    )
                  }
                >
                  Save as funnel
                </Act>
              )}
            </span>
          </div>
        );
      })}
      <ErrorText error={add.error} />
    </div>
  );
}

/**
 * A funnel's name for a path: its pages in order, or its first and last
 * when they don't fit the 60 characters a name has, so that two paths
 * only share a name when they share their ends.
 */
function funnelName(pages: string[]): string {
  const all = pages.join(" > ");
  if (all.length <= 60) return all;
  return `${pages[0]} > ... > ${pages.at(-1)}`.slice(0, 60).trim();
}
