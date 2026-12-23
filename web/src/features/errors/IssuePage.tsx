import { useSuspenseQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useOrg } from "../../shell/location";
import { ago, clock, day, plural } from "../../ui/format";
import {
  Button,
  CopyButton,
  ErrorText,
  Page,
  PageBar,
  Prop,
  SectionHead,
} from "../../ui/kit";
import {
  type AnalyticsRow,
  type ErrorIssueDetail,
  type ErrorRelease,
  errorIssueQuery,
  useResolveError,
  useSiteError,
  useUnignoreError,
} from "./data";
import { IgnoreMenu } from "./IgnoreMenu";
import { ignoreSpan, lastDay, spikeText, stateText } from "./parts";

const hour = 3_600_000;

const sourceText: Record<ErrorIssueDetail["source"], string> = {
  frontend: "the browser",
  logs: "logs",
  traffic: "5xx answers",
};

/**
 * One error issue as its own page, the address alerts link to: its week
 * an hour a bar with the service's releases on it, what is known about
 * it, its latest sample, and for a browser error where it happens on
 * the site. Resolve and Ignore until sit in the bar.
 */
export function IssuePage({ id }: { id: number }) {
  const org = useOrg();
  const i = useSuspenseQuery(errorIssueQuery(id)).data;
  const svc = {
    org,
    project: i.project,
    environment: i.environment,
    service: i.service,
  };
  const week = i.week ?? [];
  const spike = spikeText(i);
  return (
    <>
      <PageBar
        parent={
          <Link
            to="/$org/errors"
            params={{ org }}
            className="-my-[3px] inline-flex min-h-[24px] items-center hover:text-fg"
          >
            Errors
          </Link>
        }
        title={
          <span className="line-clamp-2 text-xl [overflow-wrap:anywhere]">
            {i.title}
          </span>
        }
        actions={<Actions issue={i} />}
      />
      <Page>
        <WeekChart
          week={week}
          start={Date.parse(i.week_from)}
          releases={i.releases ?? []}
          issue={i}
        />
        <dl className="props sm:grid-cols-[120px_minmax(0,1fr)]">
          <Prop label="State">
            <span className={spike ? "text-fail" : stateText[i.state]}>
              {spike ? "spiking" : i.state}
            </span>
            <span className="text-mut">{stateNote(i, spike)}</span>
          </Prop>
          <Prop label="Where">
            <Link
              to="/$org/$project/$environment/$service"
              params={svc}
              className="font-mono"
            >
              {i.project}/{i.service}
            </Link>
            <span className="text-mut">
              {" "}
              · {i.environment} · from {sourceText[i.source]}
            </span>
            {i.culprit && (
              <span className="block font-mono text-xs text-sec">
                {i.culprit}
              </span>
            )}
          </Prop>
          <Prop label="First seen">
            <span title={i.first_seen}>{ago(i.first_seen)}</span>
            {i.first_release ? (
              <>
                {" in "}
                <Link
                  to="/$org/$project/$environment/$service/releases/$number"
                  params={{ ...svc, number: String(i.first_release) }}
                >
                  release {i.first_release}
                </Link>
              </>
            ) : null}
          </Prop>
          <Prop label="Last seen">
            <span title={i.last_seen}>{ago(i.last_seen)}</span>
            {i.last_release ? (
              <>
                {" in "}
                <Link
                  to="/$org/$project/$environment/$service/releases/$number"
                  params={{ ...svc, number: String(i.last_release) }}
                >
                  release {i.last_release}
                </Link>
              </>
            ) : null}
          </Prop>
          <Prop label="Events">
            {lastDay(i).toLocaleString("en-US")} in 24 hours ·{" "}
            {week.reduce((n, c) => n + c, 0).toLocaleString("en-US")} in 7 days
            · {i.count.toLocaleString("en-US")} in all
          </Prop>
          {i.latest_trace && (
            <Prop label="Latest trace">
              <Link
                to="/$org/$project/$environment/$service/monitor/traces/$trace"
                params={{ ...svc, trace: i.latest_trace.id }}
                search={{ at: i.latest_trace.at }}
                className="font-mono"
              >
                {i.latest_trace.id.slice(0, 8)}
              </Link>{" "}
              <span className="text-mut">{ago(i.latest_trace.at)}</span>
            </Prop>
          )}
          {i.site && i.group && (
            <OnTheSite project={i.project} site={i.site} group={i.group} />
          )}
        </dl>
        {i.sample && (
          <section>
            <SectionHead right={<CopyButton text={i.sample} />}>
              Latest sample
            </SectionHead>
            <pre className="max-h-[420px] overflow-auto rounded-panel border border-line bg-side px-3 py-2 font-mono text-xs whitespace-pre-wrap text-sec">
              {i.sample}
            </pre>
          </section>
        )}
        <p className="text-xs text-faint">
          fingerprint <span className="font-mono">{i.fingerprint}</span>
        </p>
      </Page>
    </>
  );
}

function stateNote(i: ErrorIssueDetail, spike: string | undefined) {
  if (spike && i.spike) return `, ${spike}, since ${clock(i.spike.since)}`;
  if (i.state === "ignored" && i.ignored_at) {
    const span = ignoreSpan(i).long;
    const by = i.ignored_by ? ` by ${i.ignored_by}` : "";
    const quiet = span === "for good" ? "" : " · no alerts until then";
    return ` ${span},${by} ${ago(i.ignored_at)}${quiet}`;
  }
  if (i.state === "resolved" && i.resolved_at)
    return ` ${ago(i.resolved_at)}${i.resolved_by ? ` by ${i.resolved_by}` : ""}`;
  if (i.state === "regressed" && i.regressed_at)
    return ` ${ago(i.regressed_at)}, after it was resolved`;
  return "";
}

function Actions({ issue: i }: { issue: ErrorIssueDetail }) {
  const org = useOrg();
  const resolve = useResolveError();
  const unignore = useUnignoreError();
  return (
    <>
      <ErrorText error={resolve.error ?? unignore.error} />
      <Link
        to="/$org/$project/$environment/$service/monitor"
        params={{
          org,
          project: i.project,
          environment: i.environment,
          service: i.service,
        }}
        className="btn"
      >
        Logs
      </Link>
      {i.state === "ignored" ? (
        <Button
          disabled={unignore.isPending}
          title="Seen again, it regresses and alerts"
          onClick={() => unignore.mutate(i.id)}
        >
          Stop ignoring
        </Button>
      ) : (
        <IgnoreMenu issue={i} />
      )}
      {i.state !== "resolved" && i.state !== "ignored" && (
        <Button
          primary
          disabled={resolve.isPending}
          title="Mark it fixed; it comes back as regressed if it happens again"
          onClick={() => resolve.mutate(i.id)}
        >
          Resolve
        </Button>
      )}
    </>
  );
}

/**
 * The week an hour a bar, the hour running last, with a dashed line at
 * each release that went live in it and the days under it.
 */
function WeekChart({
  week,
  start,
  releases,
  issue,
}: {
  week: number[];
  start: number;
  releases: ErrorRelease[];
  issue: ErrorIssueDetail;
}) {
  const h = 64;
  const n = week.length;
  if (n === 0) return null;
  const top = Math.max(1, ...week);
  const spikeFrom = issue.spike ? Date.parse(issue.spike.since) : Infinity;
  const pct = (ms: number) => ((ms - start) / (n * hour)) * 100;
  const marks = releases
    .map((r) => ({ r, ms: Date.parse(r.live_at) }))
    .filter(({ ms }) => ms >= start)
    .sort((a, b) => b.ms - a.ms || b.r.number - a.r.number);
  let shown = Infinity;
  const labels = marks.filter(({ ms }) => {
    if (shown - pct(ms) < 8) return false;
    shown = pct(ms);
    return true;
  });
  const days = week
    .map((_, x) => start + x * hour)
    .filter((ms) => new Date(ms).getHours() === 0 && pct(ms) < 96);
  const total = week.reduce((s, c) => s + c, 0);
  return (
    <figure className="flex flex-col gap-1">
      <div className="relative h-4 text-2xs text-mut">
        {marks.every(({ ms }) => pct(ms) > 25) && (
          <span>busiest hour {top.toLocaleString("en-US")}</span>
        )}
        {labels.map(({ r, ms }) => (
          <span
            key={r.number}
            className="absolute font-mono"
            style={{ left: `${pct(ms)}%`, translate: `-${pct(ms)}%` }}
            title={`Release ${r.number} live ${day(r.live_at)} ${clock(r.live_at)}${r.source ? `: ${r.source}` : ""}`}
          >
            r{r.number}
          </span>
        ))}
      </div>
      <svg
        viewBox={`0 0 ${n} ${h}`}
        preserveAspectRatio="none"
        className="block w-full"
        style={{ height: h }}
        role="img"
        aria-label={`${total.toLocaleString("en-US")} errors in the last 7 days, an hour a bar`}
      >
        <line
          x1={0}
          y1={h - 0.5}
          x2={n}
          y2={h - 0.5}
          stroke="var(--color-line)"
          vectorEffect="non-scaling-stroke"
        />
        {week.map((c, x) => {
          if (!c) return null;
          const ms = start + x * hour;
          const bar = Math.max(2, (c / top) * h);
          return (
            <rect
              key={ms}
              x={x + 0.1}
              y={h - bar}
              width={0.8}
              height={bar}
              fill={
                ms >= spikeFrom || issue.state === "new"
                  ? "var(--color-fail)"
                  : issue.state === "regressed"
                    ? "var(--color-warn)"
                    : "var(--color-mut)"
              }
            >
              <title>{`${day(new Date(ms).toISOString())} ${clock(new Date(ms).toISOString())}: ${c}`}</title>
            </rect>
          );
        })}
        {marks.map(({ r, ms }) => {
          const x = (ms - start) / hour;
          return (
            <line
              key={r.number}
              x1={x}
              y1={0}
              x2={x}
              y2={h}
              stroke="var(--color-dash)"
              strokeDasharray="2 2"
              vectorEffect="non-scaling-stroke"
            />
          );
        })}
      </svg>
      <div className="relative h-4 text-2xs text-faint">
        {days.map((ms) => (
          <span key={ms} className="absolute" style={{ left: `${pct(ms)}%` }}>
            {new Date(ms).toLocaleDateString("en", { weekday: "short" })}
          </span>
        ))}
      </div>
    </figure>
  );
}

/**
 * Where a browser error happens on the site this week: its pages,
 * browsers and devices, and its latest visits with their replays.
 */
function OnTheSite({
  project,
  site,
  group,
}: {
  project: string;
  site: string;
  group: string;
}) {
  const org = useOrg();
  const { data, error } = useSiteError(project, site, group);
  if (error)
    return (
      <Prop label="On the site">
        <ErrorText error={error} />
      </Prop>
    );
  if (!data) return null;
  const visits = (data.recent ?? []).slice(0, 5);
  return (
    <>
      <Prop label="On the site">
        {plural(data.visitors, "visitor")} · {plural(data.sessions, "visit")}{" "}
        this week
      </Prop>
      <Shares label="Pages" rows={data.pages} total={data.count} mono />
      <Shares label="Browsers" rows={data.browsers} total={data.count} />
      <Shares label="Devices" rows={data.devices} total={data.count} />
      {visits.length > 0 && (
        <Prop label="Latest">
          <ul className="flex flex-col">
            {visits.map((o) => (
              <li key={`${o.at}-${o.session}-${o.path}`} className="flex gap-2">
                <span className="shrink-0 whitespace-nowrap text-mut tabular-nums">
                  {day(o.at)} {clock(o.at)}
                </span>
                <span className="min-w-0 flex-1 truncate font-mono">
                  {o.path}
                </span>
                <span className="hidden truncate text-mut sm:inline">
                  {[o.browser, o.os, o.device].filter(Boolean).join(" · ")}
                </span>
                {o.replay ? (
                  <Link
                    to="/$org/analytics/$project/$site/replays/$replay"
                    params={{ org, project, site, replay: o.replay }}
                    search={{ at: Date.parse(o.at) }}
                  >
                    replay
                  </Link>
                ) : (
                  <span className="text-faint">no replay</span>
                )}
              </li>
            ))}
          </ul>
        </Prop>
      )}
    </>
  );
}

/** A dimension's top three as shares of the errors: "Chrome 62% · Safari 30%". */
function Shares({
  label,
  rows,
  total,
  mono,
}: {
  label: string;
  rows: AnalyticsRow[] | null;
  total: number;
  mono?: boolean;
}) {
  const top = (rows ?? []).slice(0, 3);
  if (top.length === 0 || total === 0) return null;
  return (
    <Prop label={label}>
      {top.map((r, x) => (
        <span key={r.value}>
          {x > 0 && <span className="text-faint"> · </span>}
          <span className={mono ? "font-mono" : ""}>
            {r.label || r.value || "(none)"}
          </span>{" "}
          <span className="text-mut tabular-nums">
            {Math.round((r.count / total) * 100)}%
          </span>
        </span>
      ))}
    </Prop>
  );
}
