import { Link, useSearch } from "@tanstack/react-router";
import { useState } from "react";
import { useOrg } from "../../shell/location";
import { projectSearch } from "../../shell/scope";
import { ago } from "../../ui/format";
import { Icon } from "../../ui/icons";
import { Menu, menuItem } from "../../ui/kit";
import {
  type ErrorFacet,
  type ErrorFilter,
  type ErrorIssue,
  type ErrorList,
  useErrors,
} from "./data";
import { ignoreSpan, lastDay, seenIn, spikeText, stateText } from "./parts";

/**
 * A service's error issues as one list (Monitor's Errors view): new and
 * regressed first, then the busiest of the last 24 hours; with `during`,
 * only those seen in that stretch of time (ms).
 */
export function ErrorsView({
  filter,
  during,
  onFilter,
}: {
  filter: ErrorFilter;
  during?: readonly [from: number, to: number];
  onFilter: (next: ErrorFilter) => void;
}) {
  const list = useErrors(filter);
  const all = list.issues ?? [];
  const issues = all.filter((i) => seenIn(i, during));
  return (
    <div className="flex min-w-0 flex-col gap-3">
      {issues.length === 0 ? (
        <p className="text-mut">
          {all.length > 0
            ? `No errors seen in this time, ${all.length} outside it.`
            : filter.all
              ? "No errors seen."
              : "No open errors. New ones show here as they happen."}
        </p>
      ) : (
        <IssueTable issues={issues} withService={!filter.service} />
      )}
      <ListFoot list={list} filter={filter} onFilter={onFilter} />
    </div>
  );
}

/**
 * Error issues as a table: spiking, new and regressed first, then the
 * busiest of the last 24 hours. Issues with nothing in 24 hours that need nothing
 * from you fold away at the bottom. withService adds a Service column.
 */
export function IssueTable({
  issues: all,
  withService,
}: {
  issues: ErrorIssue[];
  withService: boolean;
}) {
  const [showQuiet, setShowQuiet] = useState(false);
  const issues = [...all].sort(byAttention);
  const live = issues.filter((i) => !isQuiet(i));
  const quiet = issues.filter(isQuiet);
  const cols = withService ? colsWithService : colsOneService;
  return (
    <div>
      <div
        aria-hidden
        className={`grid ${cols} gap-x-3 border-b border-line pb-1.5 text-xs text-faint max-sm:hidden`}
      >
        <span>State</span>
        <span>Error</span>
        {withService && <span>Service</span>}
        <span className="text-right">24 h</span>
        <span />
        <span className="text-right">Last seen</span>
      </div>
      <ul>
        {live.map((i) => (
          <IssueRow
            key={i.id}
            issue={i}
            cols={cols}
            withService={withService}
          />
        ))}
        {showQuiet &&
          quiet.map((i) => (
            <IssueRow
              key={i.id}
              issue={i}
              cols={cols}
              withService={withService}
            />
          ))}
      </ul>
      {quiet.length > 0 && (
        <button
          type="button"
          aria-expanded={showQuiet}
          onClick={() => setShowQuiet(!showQuiet)}
          className="flex w-full items-center gap-1.5 border-b border-soft py-2.5 text-left text-xs text-mut hover:text-fg"
        >
          <Icon name={showQuiet ? "chevronDown" : "chevronRight"} size={12} />
          {foldLabel(quiet)}
        </button>
      )}
    </div>
  );
}

/** Under a list: whether it was cut, and the resolved-too switch. */
export function ListFoot({
  list,
  filter,
  onFilter,
}: {
  list: ErrorList;
  filter: ErrorFilter;
  onFilter: (next: ErrorFilter) => void;
}) {
  return (
    <>
      {list.truncated && (
        <p className="text-xs text-faint">
          The newest issues only; pick a project or service to see the rest.
        </p>
      )}
      <label className="flex items-center gap-1.5 text-xs text-sec">
        <input
          type="checkbox"
          className="accent-fg"
          checked={!!filter.all}
          onChange={(e) => onFilter({ ...filter, all: e.target.checked })}
        />
        Show resolved and ignored issues too
      </label>
    </>
  );
}

const colsWithService =
  "grid-cols-[minmax(0,1fr)_auto] sm:grid-cols-[84px_minmax(0,1fr)_minmax(0,180px)_64px_72px_72px]";
const colsOneService =
  "grid-cols-[minmax(0,1fr)_auto] sm:grid-cols-[84px_minmax(0,1fr)_64px_72px_72px]";

/** Ongoing or resolved, and nothing in the last 24 hours; or ignored. */
const isQuiet = (i: ErrorIssue) =>
  i.state === "ignored" ||
  ((i.state === "ongoing" || i.state === "resolved") && lastDay(i) === 0);

function foldLabel(quiet: ErrorIssue[]): string {
  const issues = quiet.length === 1 ? "issue" : "issues";
  return quiet.some((i) => i.state === "ignored")
    ? `${quiet.length} quiet or ignored ${issues}`
    : `${quiet.length} quiet ${issues}, nothing in 24 hours`;
}

/** Spiking, new and regressed first, then the busiest, then the latest. */
const byAttention = (a: ErrorIssue, b: ErrorIssue) =>
  (a.spike ? -1 : stateOrder[a.state]) - (b.spike ? -1 : stateOrder[b.state]) ||
  lastDay(b) - lastDay(a) ||
  Date.parse(b.last_seen) - Date.parse(a.last_seen);

const stateOrder: Record<ErrorIssue["state"], number> = {
  new: 0,
  regressed: 1,
  ongoing: 2,
  resolved: 3,
  ignored: 4,
};

/**
 * Where errors are, as a path in the page header (plan item 6, a combo
 * of mocks A and B): All projects ▾ / All services ▾, and the
 * environment when there are several. Each segment is a menu with the
 * open issues of each choice (red when some are new); the services
 * segment opens once a project is picked. The counts come from the
 * errors API's facets, which ignore the project and service filter, so
 * they stay put while you switch.
 */
export function ErrorsPicker({
  facets,
  filter,
  onFilter,
}: {
  facets: ErrorFacet[];
  filter: ErrorFilter;
  onFilter: (next: ErrorFilter) => void;
}) {
  const envs = [...new Set(facets.map((f) => f.environment))].sort();
  const inEnv = facets.filter(
    (f) => !filter.environment || f.environment === filter.environment,
  );
  const projects = [...new Set(inEnv.map((f) => f.project))].sort();
  const services = inEnv
    .filter((f) => f.project === filter.project)
    .sort((a, b) => b.new - a.new || b.issues - a.issues);
  const withEnv = envs.length > 1 && !filter.environment;
  if (facets.length === 0 && !filter.project) return null;
  return (
    <span className="flex flex-wrap items-center gap-1 text-xs">
      <span className={filter.project ? "contents lg:hidden" : "contents"}>
        <Segment
          label="Project"
          text={filter.project ?? "All projects"}
          on={!!filter.project}
          items={[
            {
              key: "",
              text: "All projects",
              facets: inEnv,
              on: !filter.project,
              next: { ...filter, project: undefined, service: undefined },
            },
            ...projects.map((p) => ({
              key: p,
              text: p,
              facets: inEnv.filter((f) => f.project === p),
              on: filter.project === p,
              next: { ...filter, project: p, service: undefined },
            })),
          ]}
          onPick={onFilter}
        />
        {filter.project && (
          <span aria-hidden className="text-faint">
            /
          </span>
        )}
      </span>
      {filter.project && (
        <Segment
          label="Service"
          text={filter.service ?? "All services"}
          on={!!filter.service}
          items={[
            {
              key: "",
              text: "All services",
              facets: services,
              on: !filter.service,
              next: { ...filter, service: undefined },
            },
            ...services.map((f) => ({
              key: `${f.environment}/${f.service}`,
              text: withEnv ? `${f.service} · ${f.environment}` : f.service,
              facets: [f],
              on:
                filter.service === f.service &&
                (!filter.environment || filter.environment === f.environment),
              next: {
                ...filter,
                service: f.service,
                environment: filter.environment ?? f.environment,
              },
            })),
          ]}
          onPick={onFilter}
        />
      )}
      {envs.length > 1 && (
        <Segment
          label="Environment"
          text={filter.environment ?? "All environments"}
          on={!!filter.environment}
          items={[
            {
              key: "",
              text: "All environments",
              facets,
              on: !filter.environment,
              next: { ...filter, environment: undefined },
            },
            ...envs.map((e) => ({
              key: e,
              text: e,
              facets: facets.filter((f) => f.environment === e),
              on: filter.environment === e,
              next: { ...filter, environment: e, service: undefined },
            })),
          ]}
          onPick={onFilter}
        />
      )}
    </span>
  );
}

function Segment({
  label,
  text,
  on,
  items,
  onPick,
}: {
  label: string;
  text: string;
  on: boolean;
  items: {
    key: string;
    text: string;
    facets: ErrorFacet[];
    on: boolean;
    next: ErrorFilter;
  }[];
  onPick: (next: ErrorFilter) => void;
}) {
  const total = (fs: ErrorFacet[]) => fs.reduce((n, f) => n + f.issues, 0);
  const fresh = (fs: ErrorFacet[]) => fs.reduce((n, f) => n + f.new, 0);
  return (
    <Menu
      label={`${label}: ${text}`}
      button={
        <span className={`btn sm ${on ? "border-fg text-fg" : ""}`}>
          {text} <Icon name="chevronDown" size={12} />
        </span>
      }
    >
      {(close) => (
        <div className="max-h-80 min-w-56 overflow-y-auto">
          {items.map((it) => {
            const n = fresh(it.facets);
            return (
              <button
                key={it.key}
                type="button"
                role="menuitem"
                aria-current={it.on ? "page" : undefined}
                className={`${menuItem} w-full font-mono text-xs`}
                onClick={() => {
                  onPick(it.next);
                  close();
                }}
              >
                <span className="min-w-0 flex-1 truncate">{it.text}</span>
                <span
                  className={`tabular-nums ${n ? "text-fail" : "text-mut"}`}
                >
                  {total(it.facets)}
                  {n > 0 && ` · ${n} new`}
                </span>
              </button>
            );
          })}
        </div>
      )}
    </Menu>
  );
}

function IssueRow({
  issue: i,
  cols,
  withService,
}: {
  issue: ErrorIssue;
  cols: string;
  withService: boolean;
}) {
  const org = useOrg();
  const { project } = projectSearch(useSearch({ strict: false }));
  const day = lastDay(i);
  const where = `${i.project}/${i.service}`;
  const state = i.spike ? "spiking" : i.state;
  const tone = i.spike ? "text-fail" : stateText[i.state];
  const note = spikeText(i) ?? releaseNote(i);
  const sub = [
    i.culprit && { key: "culprit", text: i.culprit, mono: "font-mono" },
    note && { key: "note", text: note, mono: "" },
  ].filter((p) => !!p);
  return (
    <li className="border-b border-soft">
      <Link
        to="/$org/errors/$id"
        params={{ org, id: String(i.id) }}
        search={{ project }}
        className={`grid w-full ${cols} items-baseline gap-x-3 py-2 text-left text-fg no-underline hover:bg-hover`}
      >
        <span className={`text-xs max-sm:hidden ${tone}`}>
          {state}
          {i.state === "ignored" && (
            <span className="block">{ignoreSpan(i).short}</span>
          )}
        </span>
        <span className="min-w-0">
          <span className="flex gap-2 text-xs sm:hidden">
            <span className={`shrink-0 ${tone}`}>
              {state}
              {i.state === "ignored" && ` ${ignoreSpan(i).short}`}
            </span>
            {withService && (
              <span className="truncate font-mono text-sec">{where}</span>
            )}
          </span>
          <span
            className={`line-clamp-2 [overflow-wrap:anywhere] sm:line-clamp-1 ${day ? "" : "text-sec"}`}
            title={i.title}
          >
            {i.title}
          </span>
          {sub.length > 0 && (
            <span className="block truncate text-xs text-faint">
              {sub.map((p, x) => (
                <span key={p.key} className={p.mono}>
                  {x > 0 && " · "}
                  {p.text}
                </span>
              ))}
            </span>
          )}
        </span>
        {withService && (
          <span className="hidden min-w-0 truncate font-mono text-xs text-sec sm:block">
            {where}
            {i.environment !== "production" && (
              <span className="ml-1.5 font-sans text-faint">
                {i.environment}
              </span>
            )}
          </span>
        )}
        <span
          className={`text-right font-mono text-xs tabular-nums ${day ? "" : "text-faint"}`}
          title={`${day} in the last 24 hours, ${i.count} in all`}
        >
          {day.toLocaleString("en-US")}
        </span>
        <span className="hidden self-center sm:block">
          <Spark trend={i.trend ?? []} state={i.spike ? "new" : i.state} />
        </span>
        <span
          className={`hidden text-right text-xs sm:block ${day ? "" : "text-faint"}`}
        >
          {ago(i.last_seen)}
        </span>
      </Link>
    </li>
  );
}

/** Only when it says something: the release it came back or started in. */
function releaseNote(i: ErrorIssue): string | undefined {
  if (i.state === "regressed" && i.last_release)
    return `back in r${i.last_release}`;
  if (i.state === "new" && i.first_release) return `new in r${i.first_release}`;
}

/** The last 24 hours as one bar an hour; empty hours a faint baseline. */
export function Spark({
  trend,
  state,
}: {
  trend: number[];
  state: ErrorIssue["state"];
}) {
  const h = 16;
  const top = Math.max(1, ...trend);
  const fill =
    state === "new"
      ? "var(--color-fail)"
      : state === "regressed"
        ? "var(--color-warn)"
        : "var(--color-mut)";
  const bars = (pick: (n: number) => boolean) =>
    trend
      .map((n, x) => {
        const bar = n ? Math.max(2, (n / top) * h) : 1;
        return pick(n) ? `M${x * 3 + 1} ${h}V${h - bar}` : "";
      })
      .join("");
  return (
    <svg width={72} height={h} aria-hidden className="ml-auto block">
      <path
        d={bars((n) => n === 0)}
        stroke="var(--color-line)"
        strokeWidth={2}
      />
      <path d={bars((n) => n > 0)} stroke={fill} strokeWidth={2} />
    </svg>
  );
}
