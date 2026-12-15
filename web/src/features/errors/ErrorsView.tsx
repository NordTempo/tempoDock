import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useOrg } from "../../shell/location";
import { ago, since } from "../../ui/format";
import { Icon } from "../../ui/icons";
import { Button, ErrorText, Menu, menuItem } from "../../ui/kit";
import {
  type ErrorFacet,
  type ErrorFilter,
  type ErrorIssue,
  useErrorIssue,
  useErrors,
  useIgnoreError,
  useResolveError,
} from "./data";

const stateText: Record<ErrorIssue["state"], string> = {
  new: "text-fail",
  regressed: "text-warn-text",
  ongoing: "text-mut",
  resolved: "text-faint",
  ignored: "text-faint",
};

/**
 * Error issues as one list: new and regressed first, then the busiest
 * of the last 24 hours. Issues with nothing in 24 hours that need
 * nothing from you fold away at the bottom. The org page shows a
 * Service column; a service's tab, fixed to one service, leaves it out.
 */
export function ErrorsView({
  filter,
  onFilter,
}: {
  filter: ErrorFilter;
  onFilter: (next: ErrorFilter) => void;
}) {
  const list = useErrors(filter);
  const [showQuiet, setShowQuiet] = useState(false);
  const withService = !filter.service;
  const issues = [...(list.issues ?? [])].sort(byAttention);
  const live = issues.filter((i) => !isQuiet(i));
  const quiet = issues.filter(isQuiet);
  const cols = withService ? colsWithService : colsOneService;
  return (
    <div className="flex min-w-0 flex-col gap-3">
      {issues.length === 0 ? (
        <p className="text-mut">
          {filter.all
            ? "No errors seen."
            : "No open errors. New ones show here as they happen."}
        </p>
      ) : (
        <div>
          <div
            aria-hidden
            className={`grid ${cols} gap-x-3 border-b border-line pb-1.5 text-xs text-faint`}
          >
            <span>State</span>
            <span>Error</span>
            {withService && <span className="hidden sm:block">Service</span>}
            <span className="text-right">24 h</span>
            <span className="hidden sm:block" />
            <span className="hidden text-right sm:block">Last seen</span>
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
              <Icon
                name={showQuiet ? "chevronDown" : "chevronRight"}
                size={12}
              />
              {foldLabel(quiet)}
            </button>
          )}
        </div>
      )}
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
    </div>
  );
}

const colsWithService =
  "grid-cols-[72px_minmax(0,1fr)_56px] sm:grid-cols-[84px_minmax(0,1fr)_minmax(0,180px)_64px_72px_72px]";
const colsOneService =
  "grid-cols-[72px_minmax(0,1fr)_56px] sm:grid-cols-[84px_minmax(0,1fr)_64px_72px_72px]";

const lastDay = (i: ErrorIssue) => (i.trend ?? []).reduce((n, c) => n + c, 0);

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

/** New and regressed first, then the most in 24 hours, then the latest. */
const byAttention = (a: ErrorIssue, b: ErrorIssue) =>
  stateOrder[a.state] - stateOrder[b.state] ||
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
 * How many open issues are new, regressed and ongoing, for the page
 * header: "1 new · 2 regressed · 5 ongoing".
 */
export function ErrorsSummary({ filter }: { filter: ErrorFilter }) {
  const issues = useErrors(filter).issues ?? [];
  const n = (s: ErrorIssue["state"]) =>
    issues.filter((i) => i.state === s).length;
  const parts = [
    { text: `${n("new")} new`, n: n("new"), className: stateText.new },
    {
      text: `${n("regressed")} regressed`,
      n: n("regressed"),
      className: stateText.regressed,
    },
    { text: `${n("ongoing")} ongoing`, n: n("ongoing"), className: "" },
  ].filter((p) => p.n > 0);
  if (parts.length === 0) return null;
  return (
    <span className="text-sm text-mut">
      {parts.map((p, x) => (
        <span key={p.text}>
          {x > 0 && " · "}
          <span className={p.className}>{p.text}</span>
        </span>
      ))}
    </span>
  );
}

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
  filter,
  onFilter,
}: {
  filter: ErrorFilter;
  onFilter: (next: ErrorFilter) => void;
}) {
  const facets = useErrors(filter).facets ?? [];
  const envs = [...new Set(facets.map((f) => f.environment))].sort();
  const inEnv = facets.filter(
    (f) => !filter.environment || f.environment === filter.environment,
  );
  const projects = [...new Set(inEnv.map((f) => f.project))].sort();
  const services = inEnv
    .filter((f) => f.project === filter.project)
    .sort((a, b) => b.new - a.new || b.issues - a.issues);
  const withEnv = envs.length > 1 && !filter.environment;
  return (
    <span className="flex flex-wrap items-center gap-1 text-xs">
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
        <>
          <span aria-hidden className="text-faint">
            /
          </span>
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
        </>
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
  const [open, setOpen] = useState(false);
  const day = lastDay(i);
  const where = `${i.project}/${i.service}`;
  const note = releaseNote(i);
  const sub = [
    i.culprit && { key: "culprit", text: i.culprit, mono: "font-mono" },
    note && { key: "note", text: note, mono: "" },
  ].filter((p) => !!p);
  return (
    <li className="border-b border-soft">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className={`grid w-full ${cols} items-baseline gap-x-3 py-2 text-left hover:bg-hover`}
      >
        <span className={`text-xs ${stateText[i.state]}`}>{i.state}</span>
        <span className="min-w-0">
          <span
            className={`block truncate ${day ? "" : "text-sec"}`}
            title={i.title}
          >
            {i.title}
          </span>
          {(withService || sub.length > 0) && (
            <span
              className={`truncate text-xs text-faint ${sub.length ? "block" : "block sm:hidden"}`}
            >
              {withService && (
                <span className="font-mono sm:hidden">
                  {where}
                  {sub.length > 0 && " · "}
                </span>
              )}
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
          {day}
        </span>
        <span className="hidden self-center sm:block">
          <Spark trend={i.trend ?? []} state={i.state} />
        </span>
        <span
          className={`hidden text-right text-xs sm:block ${day ? "" : "text-faint"}`}
        >
          {ago(i.last_seen)}
        </span>
      </button>
      {open && <IssueDetail issue={i} />}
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
function Spark({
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

function IssueDetail({ issue: i }: { issue: ErrorIssue }) {
  const org = useOrg();
  const detail = useErrorIssue(i.id);
  const resolve = useResolveError();
  const ignore = useIgnoreError();
  const svc = {
    org,
    project: i.project,
    environment: i.environment,
    service: i.service,
  };
  return (
    <div className="flex flex-col gap-2 bg-panel px-3 py-3">
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1 text-xs [&_dt]:text-mut">
        <dt>First seen</dt>
        <dd>
          {since(i.first_seen)} ago
          {i.first_release ? (
            <>
              {" in "}
              <Link
                to="/$org/$project/$environment/$service/history/$number"
                params={{ ...svc, number: String(i.first_release) }}
              >
                release {i.first_release}
              </Link>
            </>
          ) : null}
        </dd>
        <dt>Events</dt>
        <dd>
          {lastDay(i)} in 24 hours, {i.count} in all, from {i.source}
        </dd>
        <dt>Last seen</dt>
        <dd>
          {since(i.last_seen)} ago
          {i.last_release ? ` in release ${i.last_release}` : ""}
        </dd>
        {detail.data?.latest_trace && (
          <>
            <dt>Latest trace</dt>
            <dd>
              <Link
                to="/$org/$project/$environment/$service/requests/traces/$trace"
                params={{ ...svc, trace: detail.data.latest_trace.id }}
                search={{ at: detail.data.latest_trace.at }}
              >
                {detail.data.latest_trace.id.slice(0, 8)}
              </Link>{" "}
              {since(detail.data.latest_trace.at)} ago
            </dd>
          </>
        )}
        {i.ignored_at && (
          <>
            <dt>Ignored</dt>
            <dd>
              {since(i.ignored_at)} ago
              {i.ignored_by && ` by ${i.ignored_by}`}
            </dd>
          </>
        )}
        {i.resolved_at && !i.ignored_at && (
          <>
            <dt>Resolved</dt>
            <dd>
              {since(i.resolved_at)} ago
              {i.resolved_by && ` by ${i.resolved_by}`}
            </dd>
          </>
        )}
      </dl>
      {detail.data?.sample ? (
        <pre className="max-h-[320px] overflow-auto rounded-panel border border-line bg-side px-3 py-2 font-mono text-xs whitespace-pre-wrap text-sec">
          {detail.data.sample}
        </pre>
      ) : (
        <ErrorText error={detail.error} />
      )}
      <div className="flex items-center gap-2">
        {i.state !== "resolved" && i.state !== "ignored" && (
          <Button
            small
            disabled={resolve.isPending}
            title="Mark it fixed; it comes back as regressed if it happens again"
            onClick={() => resolve.mutate(i.id)}
          >
            Resolve
          </Button>
        )}
        <Button
          small
          disabled={ignore.isPending}
          title={
            i.state === "ignored"
              ? "Seen again, it regresses and alerts"
              : "Never show or alert on this error again"
          }
          onClick={() =>
            ignore.mutate({ id: i.id, ignore: i.state !== "ignored" })
          }
        >
          {i.state === "ignored" ? "Stop ignoring" : "Ignore"}
        </Button>
        <ErrorText error={resolve.error ?? ignore.error} />
        <Link
          to="/$org/$project/$environment/$service/logs"
          params={svc}
          className="text-xs text-mut hover:text-fg hover:underline"
        >
          Logs →
        </Link>
        <span className="ml-auto text-xs text-faint">
          fingerprint{" "}
          <span className="font-mono">{i.fingerprint.slice(0, 12)}</span>
        </span>
      </div>
    </div>
  );
}
