import { Link } from "@tanstack/react-router";
import { Fragment, useId, useState, useSyncExternalStore } from "react";
import type { ServiceView } from "../../data/types";
import { useOrg } from "../../shell/location";
import { ago, plural } from "../../ui/format";
import { Glyph } from "../../ui/kit";
import { serviceState, toneText } from "../../ui/status";
import { AlertLink, alertText } from "../alerts/source";
import { groupAlerts, groupTitle } from "../alerts/summary";
import { Spark } from "../analytics/parts";
import { dockBuilt } from "../service/builtImage";
import { shortImage } from "../service/releases";
import type { BoardProject } from "./board";
import { ProjectGrid } from "./ProjectGrid";
import { stages } from "./pipeline";
import { splitQuiet } from "./quiet";

const NAMED = 4;
const ALERTS_SHOWN = 2;

const wide = "(min-width: 80rem)";
const medium = "(min-width: 48rem)";
const subscribe = (change: () => void) => {
  const lists = [wide, medium].map((q) => window.matchMedia(q));
  for (const l of lists) l.addEventListener("change", change);
  return () => {
    for (const l of lists) l.removeEventListener("change", change);
  };
};
const columns = () =>
  window.matchMedia(wide).matches
    ? 3
    : window.matchMedia(medium).matches
      ? 2
      : 1;

/**
 * Projects as a board, worst first: a cell each with its services, what
 * needs someone and its traffic, and with `fold` the quiet ones below, a
 * line each (splitQuiet). A cell with more than one environment opens
 * below its row to the pipeline (ProjectGrid). `traffic` is each
 * project's requests per hour from `since` (ms), the last hour so far.
 */
export function Board({
  projects,
  fold,
  traffic,
}: {
  projects: BoardProject[];
  fold: boolean;
  traffic: { since: number; projects: Map<string, number[]> } | undefined;
}) {
  const [open, setOpen] = useState<string>();
  const id = useId();
  const cols = useSyncExternalStore(subscribe, columns);
  const { cells, quiet } = fold
    ? splitQuiet(projects, cols)
    : { cells: projects, quiet: [] };
  const at = cells.findIndex((p) => p.overview.project.name === open);
  const rowEnd =
    at < 0 ? -1 : Math.min(cells.length - 1, at - (at % cols) + cols - 1);
  const opened = cells[at];
  return (
    <>
      <div className="grid grid-cols-1 border-t border-l border-line md:grid-cols-2 xl:grid-cols-3">
        {cells.map((p, i) => {
          const name = p.overview.project.name;
          return (
            <Fragment key={p.overview.project.id}>
              <Cell
                project={p}
                hours={traffic?.projects.get(name)}
                since={traffic?.since ?? 0}
                open={open === name}
                panel={`${id}-pipeline`}
                onToggle={() => setOpen(open === name ? undefined : name)}
              />
              {i === rowEnd && opened && (
                <div
                  id={`${id}-pipeline`}
                  className="col-span-full border-r border-b border-line px-4 pt-4 pb-2"
                >
                  <ProjectGrid overview={opened.overview} />
                </div>
              )}
            </Fragment>
          );
        })}
      </div>
      {quiet.length > 0 && <Quiet projects={quiet} />}
    </>
  );
}

const edge: Partial<Record<number, string>> = {
  4: "shadow-[inset_0_2px_0_var(--color-fail)]",
  3: "shadow-[inset_0_2px_0_var(--color-prog)]",
  2: "shadow-[inset_0_2px_0_var(--color-warn)]",
};

const HOUR = 3_600_000;

/**
 * Hours for a line: the hour so far scaled to a whole one, so a line
 * doesn't dip at the start of every hour; left out in its first minutes.
 */
function lineOf(hours: number[], since: number, now = Date.now()) {
  const elapsed = now - (since + (hours.length - 1) * HOUR);
  const last = hours.at(-1) ?? 0;
  if (elapsed < 10 * 60_000) return hours.slice(0, -1);
  return [...hours.slice(0, -1), (last * HOUR) / Math.min(elapsed, HOUR)];
}

function Cell({
  project: p,
  hours,
  since,
  open,
  panel,
  onToggle,
}: {
  project: BoardProject;
  hours: number[] | undefined;
  since: number;
  open: boolean;
  panel: string;
  onToggle: () => void;
}) {
  const org = useOrg();
  const project = p.overview.project.name;
  const { previews, lanes } = stages(p.overview.environments);
  const envs = [
    ...lanes.map((e) => e.environment.name),
    ...(previews.length > 0 ? [plural(previews.length, "preview")] : []),
  ];
  const tone = edge[p.rank] ?? "";
  const groups = groupAlerts(p.alerts);
  const total = hours?.reduce((a, b) => a + b, 0) ?? 0;
  return (
    <section
      aria-label={project}
      className={`flex min-w-0 flex-col gap-2 border-r border-b border-line px-4 pt-3.5 pb-3 ${tone}`}
    >
      <div className="flex items-baseline gap-2">
        <Link
          to="/$org/$project"
          params={{ org, project }}
          className="truncate text-md font-semibold no-underline hover:underline"
        >
          {project}
        </Link>
        <span className="ml-auto text-xs whitespace-nowrap text-mut">
          {plural(p.services.length, "service")}
        </span>
      </div>
      {envs.length > 1 && (
        <button
          type="button"
          aria-expanded={open}
          aria-controls={open ? panel : undefined}
          onClick={onToggle}
          className="-mt-1 self-start truncate text-left text-xs text-mut hover:text-fg"
        >
          {envs.join(" · ")} <span aria-hidden>{open ? "▴" : "▾"}</span>
        </button>
      )}
      <Services project={project} services={p.services} />
      {groups.slice(0, ALERTS_SHOWN).map((g) => {
        const { text, cli } = alertText(g.lead);
        const title = groupTitle(g);
        return (
          <div key={g.lead.id} className="flex items-center gap-2.5">
            <span
              className={
                g.lead.severity === "critical" ? "text-fail" : "text-warn"
              }
            >
              <Glyph char={g.lead.severity === "critical" ? "✕" : "▲"} />
              <span className="sr-only">{g.lead.severity}</span>
            </span>
            <span
              className="min-w-0 flex-1 truncate"
              title={text ? `${title}\n${text}` : title}
            >
              {title}
            </span>
            <AlertLink
              alert={g.lead}
              className="btn sm no-underline"
              title={cli}
            />
          </div>
        );
      })}
      {groups.length > ALERTS_SHOWN && (
        <Link to="/$org/inbox" params={{ org }} className="text-xs text-mut">
          {groups.length - ALERTS_SHOWN} more in the Inbox
        </Link>
      )}
      {p.ahead && (
        <div className="flex items-center gap-2.5">
          <span className="text-mut" aria-hidden>
            ↑
          </span>
          <span className="min-w-0 flex-1 truncate">
            {p.ahead.services.length === 1
              ? `${p.ahead.from} has a newer ${p.ahead.services[0]}`
              : `${p.ahead.from} has ${p.ahead.services.length} newer services`}
          </span>
          <Link
            to="/$org/$project/compare"
            params={{ org, project }}
            search={{ from: p.ahead.from, to: p.ahead.to, promote: true }}
            className="btn sm no-underline"
            title={`Promote ${p.ahead.from}'s images to ${p.ahead.to}`}
          >
            Promote →
          </Link>
        </div>
      )}
      {p.staged && (
        <div className="flex items-center gap-2.5">
          <span className="min-w-0 flex-1 truncate text-warn">
            {p.staged.count} staged in {p.staged.environment}
          </span>
          <Link
            to="/$org/$project/$environment"
            params={{ org, project, environment: p.staged.environment }}
            className="btn sm no-underline"
          >
            Review
          </Link>
        </div>
      )}
      <div className="mt-auto flex items-end gap-2.5 pt-1 text-xs text-mut">
        <span>
          {p.deploying ? (
            <span className="text-prog">deploying</span>
          ) : p.last ? (
            <span title={new Date(p.last).toLocaleString()}>
              deployed {ago(new Date(p.last).toISOString())}
            </span>
          ) : (
            "never deployed"
          )}
        </span>
        {total > 0 && hours && (
          <>
            <span title="Requests in the last 24 hours">
              {compact.format(total)}/day
            </span>
            <Spark
              values={lineOf(hours, since)}
              className="ml-auto h-[26px] w-[92px]"
            />
          </>
        )}
      </div>
    </section>
  );
}

const compact = new Intl.NumberFormat("en", {
  notation: "compact",
  maximumFractionDigits: 1,
});

/**
 * A cell's services by name, those with something going on first; past
 * five, four by name and a dot for each of the rest.
 */
function Services({
  project,
  services,
}: {
  project: string;
  services: ServiceView[];
}) {
  const org = useOrg();
  if (services.length === 0) return <p className="text-mut">No services yet</p>;
  const ordered = [...services].sort(
    (a, b) =>
      Number(serviceState(a).tone === "ok") -
      Number(serviceState(b).tone === "ok"),
  );
  const cut = ordered.length > NAMED + 1 ? NAMED : ordered.length;
  const named = ordered.slice(0, cut);
  const rest = ordered.slice(cut);
  return (
    <ul className="flex flex-col gap-0.5">
      {named.map((s) => {
        const state = serviceState(s);
        const serving = s.active_release;
        const domain = s.domains[0]?.hostname;
        return (
          <li key={s.service.id} className="flex min-w-0 items-baseline gap-2">
            <Link
              to="/$org/$project/$environment/$service"
              params={{
                org,
                project,
                environment: s.service.environment,
                service: s.service.name,
              }}
              className="flex min-w-0 items-baseline gap-2 no-underline hover:underline"
            >
              <span className={toneText[state.tone]} title={state.label}>
                <Glyph char={state.glyph ?? "●"} />
              </span>
              <span className="whitespace-nowrap">{s.service.name}</span>
              {serving && (
                <span className="font-mono text-xs text-mut">
                  r{serving.number}
                </span>
              )}
            </Link>
            <span className="min-w-0 truncate text-mut">
              {state.tone !== "ok" ? (
                <span className={toneText[state.tone]}>{state.label}</span>
              ) : domain ? (
                domain
              ) : serving && !dockBuilt(serving.image_ref) ? (
                shortImage(serving.image_ref)
              ) : null}
            </span>
          </li>
        );
      })}
      {rest.length > 0 && (
        <li className="flex flex-wrap items-center gap-x-1 text-xs text-mut">
          {rest.map((s) => {
            const state = serviceState(s);
            return (
              <span
                key={s.service.id}
                className={toneText[state.tone]}
                title={`${s.service.name}: ${state.label}`}
              >
                <Glyph char="●" />
              </span>
            );
          })}
          <span className="ml-1">
            +{rest.length}{" "}
            {rest.every((s) => serviceState(s).tone === "ok")
              ? "running"
              : "more"}
          </span>
          <span className="sr-only">
            :{" "}
            {rest
              .map((s) => `${s.service.name} ${serviceState(s).label}`)
              .join(", ")}
          </span>
        </li>
      )}
    </ul>
  );
}

/** Projects with nothing going on, a line each. */
function Quiet({ projects }: { projects: BoardProject[] }) {
  const org = useOrg();
  return (
    <section aria-labelledby="quiet-head" className="mt-2">
      <h2
        id="quiet-head"
        className="mb-2 flex items-baseline gap-2.5 text-lg font-semibold"
      >
        Quiet
        <span className="text-xs font-normal text-mut">
          {plural(projects.length, "project")}, nothing deployed in 7 days
        </span>
      </h2>
      <ul className="grid grid-cols-1 gap-x-7 border-t border-line sm:grid-cols-2 xl:grid-cols-4">
        {projects.map((p) => {
          const project = p.overview.project.name;
          const running = p.services.some(
            (s) => s.service.status.state === "running",
          );
          return (
            <li
              key={p.overview.project.id}
              className="flex min-w-0 items-baseline gap-2 border-b border-soft py-2"
            >
              <span className={running ? "text-ok" : "text-mut"}>
                <Glyph char={running ? "●" : "○"} />
                <span className="sr-only">
                  {running ? "running" : "not running"}
                </span>
              </span>
              <Link
                to="/$org/$project"
                params={{ org, project }}
                className="truncate no-underline hover:underline"
              >
                {project}
              </Link>
              <span className="text-xs text-mut">
                {p.services.length}
                <span className="sr-only"> services</span>
              </span>
              <span className="ml-auto text-xs whitespace-nowrap text-mut">
                {p.last ? ago(new Date(p.last).toISOString()) : "never"}
              </span>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
