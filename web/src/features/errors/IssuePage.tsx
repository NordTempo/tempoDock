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
} from "../../ui/kit";
import { DoneMenu } from "./DoneMenu";
import {
  type ErrorIssueDetail,
  errorIssueQuery,
  useReopenError,
  useSiteError,
} from "./data";
import { isOpen, plainText, says, titleOf, tone } from "./parts";

const hour = 3_600_000;

/** A quieter issue would close by itself again within the hour. */
const seenThisWeek = (i: ErrorIssueDetail) =>
  Date.now() - Date.parse(i.last_seen) < 7 * 24 * hour;

/**
 * One error issue as its own page, the address alerts link to: how it is
 * doing in a sentence, what it said last, its week an hour a bar, and the
 * facts. Done sits in the bar while it is open, Reopen once it is not,
 * unless a week without it closed it.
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
  const { lead, rest } = says(i);
  const seen = (at: string, release: number | undefined) => (
    <>
      <span title={at}>{ago(at)}</span>
      {release ? (
        <>
          {" in "}
          <Link
            to="/$org/$project/$environment/$service/releases/$number"
            params={{ ...svc, number: String(release) }}
          >
            release {release}
          </Link>
        </>
      ) : null}
    </>
  );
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
          <span className="line-clamp-3 text-xl [overflow-wrap:anywhere]">
            {titleOf(i)}
          </span>
        }
        actions={<Actions issue={i} />}
      />
      <Page>
        <p className="text-base">
          <span className={`font-semibold ${tone(i)}`}>{lead}</span>
          {rest}
        </p>
        {i.sample && (
          <div className="relative">
            <pre className="max-h-[300px] overflow-auto rounded-panel border border-line py-2 pr-16 pl-3 font-mono text-xs whitespace-pre-wrap">
              {plainText(i.sample)}
            </pre>
            <span className="absolute top-1.5 right-1.5 bg-page">
              <CopyButton text={plainText(i.sample)} />
            </span>
          </div>
        )}
        <section>
          <h2 className="pb-1 font-semibold">Last 7 days</h2>
          <WeekChart week={week} start={Date.parse(i.week_from)} issue={i} />
        </section>
        <dl className="props sm:grid-cols-[120px_minmax(0,1fr)]">
          <Prop label="Service">
            <Link
              to="/$org/$project/$environment/$service"
              params={svc}
              className="font-mono"
            >
              {i.project}/{i.service}
            </Link>
            {i.environment !== "production" && ` in ${i.environment}`}
          </Prop>
          {i.culprit && (
            <Prop label="In the code">
              <span className="font-mono text-xs wrap-anywhere">
                {i.culprit}
              </span>
            </Prop>
          )}
          <Prop label="First seen">{seen(i.first_seen, i.first_release)}</Prop>
          <Prop label="Last seen">{seen(i.last_seen, i.last_release)}</Prop>
          <Prop label="In all">{i.count.toLocaleString("en-US")}</Prop>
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
              {ago(i.latest_trace.at)}
            </Prop>
          )}
          {i.site && i.group && (
            <Visitors project={i.project} site={i.site} group={i.group} />
          )}
        </dl>
      </Page>
    </>
  );
}

function Actions({ issue: i }: { issue: ErrorIssueDetail }) {
  const org = useOrg();
  const reopen = useReopenError();
  return (
    <>
      <ErrorText error={reopen.error} />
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
      {isOpen(i) ? (
        <DoneMenu issue={i} />
      ) : (
        (i.state === "ignored" || seenThisWeek(i)) && (
          <Button
            disabled={reopen.isPending}
            onClick={() => reopen.mutate(i.id)}
          >
            Reopen
          </Button>
        )
      )}
    </>
  );
}

/**
 * The week an hour a bar, the hour running last, with the days under it.
 * The hours since it began, came back or began to spike have its tone.
 */
function WeekChart({
  week,
  start,
  issue: i,
}: {
  week: number[];
  start: number;
  issue: ErrorIssueDetail;
}) {
  const h = 56;
  const n = week.length;
  const top = Math.max(1, ...week);
  const total = week.reduce((s, c) => s + c, 0).toLocaleString("en-US");
  const pct = (ms: number) => ((ms - start) / (n * hour)) * 100;
  const from =
    Date.parse(i.spike?.since ?? i.regressed_at ?? i.first_seen) - hour;
  const days = week
    .map((_, x) => start + x * hour)
    .filter((ms) => new Date(ms).getHours() === 0 && pct(ms) < 96);
  return (
    <figure className="flex flex-col gap-1">
      <figcaption className="text-xs text-sec">
        {total} errors, busiest hour{" "}
        {Math.max(0, ...week).toLocaleString("en-US")}
      </figcaption>
      <svg
        viewBox={`0 0 ${n} ${h}`}
        preserveAspectRatio="none"
        className={`block w-full ${tone(i)}`}
        style={{ height: h }}
        role="img"
        aria-label={`${total} errors in the last 7 days, an hour a bar`}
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
          const at = new Date(ms).toISOString();
          return (
            <rect
              key={ms}
              x={x + 0.1}
              y={h - bar}
              width={0.8}
              height={bar}
              fill={tone(i) && ms > from ? "currentColor" : "var(--color-mut)"}
            >
              <title>{`${day(at)} ${clock(at)}: ${c}`}</title>
            </rect>
          );
        })}
      </svg>
      <div className="relative h-4 text-2xs text-sec">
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
 * Who hit a browser error on its site this week, in a line: how many
 * visitors, the page and browser most of them had, the latest replay.
 */
function Visitors({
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
      <Prop label="Visitors">
        <ErrorText error={error} />
      </Prop>
    );
  if (!data) return null;
  const replay = data.recent?.find((o) => o.replay);
  return (
    <Prop label="Visitors">
      {plural(data.visitors, "visitor")} this week
      {[data.pages?.[0], data.browsers?.[0]].map(
        (r) =>
          r && (
            <span key={r.value}>
              {" · "}
              {r.label || r.value || "(none)"}{" "}
              {Math.round((r.count / Math.max(1, data.count)) * 100)}%
            </span>
          ),
      )}
      {replay?.replay && (
        <>
          {" · "}
          <Link
            to="/$org/analytics/$project/$site/replays/$replay"
            params={{ org, project, site, replay: replay.replay }}
            search={{ at: Date.parse(replay.at) }}
          >
            latest replay
          </Link>
        </>
      )}
    </Prop>
  );
}
