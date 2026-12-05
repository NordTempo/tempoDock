import {
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useOrg } from "../../shell/location";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { clock, day, elapsed } from "../../ui/format";
import {
  type Filter,
  type SessionFlag,
  type SiteSession,
  type StatsRange,
  sessionFlags,
  siteSessionQuery,
  siteSessionsQuery,
  siteStatsQuery,
} from "./data";
import { count, country, duration } from "./parts";
import { bounds } from "./ranges";

// A site's sessions (ADR 0120): its visits one by one, newest first, with
// the flags that narrow them. A row opens to the visit's events in order,
// each page view with the server that answered it and how fast: what the
// proxy and the script saw together.

const flagLabels: Record<SessionFlag, string> = {
  long: "Longer than 30s",
  bounced: "Bounced",
  goal: "Reached a goal",
  replay: "Has a replay",
  slow: "Slow pages",
  error: "Had an error",
};

/** A first byte this slow (ms) marks a page, as the store's slow flag does. */
const slowByte = 1000;

const iso = (ms: number) => new Date(ms).toISOString();

export function SessionsView({
  project,
  site,
  range,
  filters,
  only,
  onOnly,
}: {
  project: string;
  site: string;
  range: StatsRange;
  filters: Filter[];
  only: SessionFlag[];
  onOnly: (only: SessionFlag[]) => void;
}) {
  const query = siteSessionsQuery(project, site, range, filters, only);
  const { data, error, refetch, hasNextPage, fetchNextPage, isFetching } =
    useInfiniteQuery(query);
  const queryClient = useQueryClient();
  const [open, setOpen] = useState<string>();
  if (error) return <ErrorBlock error={error} onRetry={() => refetch()} />;
  const first = data?.pages[0];
  const sessions = data?.pages.flatMap((p) => p.sessions ?? []) ?? [];
  const [from, to] = bounds(range);
  const days = to - from > 86_400_000;
  return (
    <div className="flex flex-col gap-3">
      <Band project={project} site={site} range={range} filters={filters} />
      <div className="flex flex-wrap gap-1.5">
        {sessionFlags.map((f) => (
          <button
            key={f}
            type="button"
            className="btn sm aria-pressed:border-info-bg aria-pressed:bg-info-bg/40 aria-pressed:text-info"
            aria-pressed={only.includes(f)}
            onClick={() =>
              onOnly(
                only.includes(f) ? only.filter((x) => x !== f) : [...only, f],
              )
            }
          >
            {flagLabels[f]}
          </button>
        ))}
      </div>
      {first && !first.store_online && (
        <p className="text-warn-text">{first.store_error}</p>
      )}
      {!data && <p className="text-mut">Loading…</p>}
      {data && (
        <div className="border-t border-line text-sm">
          <div className="grid h-8 grid-cols-[44px_minmax(0,1fr)_minmax(0,1.3fr)_28px_60px] items-center gap-2 px-1.5 text-xs text-mut sm:gap-2.5 sm:grid-cols-[52px_minmax(110px,1fr)_minmax(0,1.6fr)_minmax(0,1fr)_54px_64px_96px]">
            <span>Started</span>
            <span>Where</span>
            <span>Entry → exit</span>
            <span className="hidden sm:block">Source · browser</span>
            <span className="text-right">Pages</span>
            <span className="text-right">Length</span>
            <span className="hidden sm:block" />
          </div>
          <ul>
            {sessions.map((x) => (
              <Row
                key={x.id}
                session={x}
                days={days}
                open={open === x.id}
                onToggle={() => setOpen(open === x.id ? undefined : x.id)}
                project={project}
                site={site}
              />
            ))}
          </ul>
          {sessions.length === 0 && first?.store_online && (
            <p className="py-3 text-mut">
              No sessions in this range{only.length > 0 && " with these flags"}.
            </p>
          )}
        </div>
      )}
      <div className="flex gap-2">
        {hasNextPage && (
          <button
            type="button"
            className="btn sm"
            disabled={isFetching}
            onClick={() => fetchNextPage()}
          >
            Older sessions
          </button>
        )}
        {data && data.pageParams[0] !== "" && (
          <button
            type="button"
            className="btn sm"
            disabled={isFetching}
            onClick={() =>
              queryClient.resetQueries({ queryKey: query.queryKey })
            }
          >
            Newest sessions
          </button>
        )}
      </div>
    </div>
  );
}

/** The range's sessions in numbers, from the overview the Overview reads. */
function Band({
  project,
  site,
  range,
  filters,
}: {
  project: string;
  site: string;
  range: StatsRange;
  filters: Filter[];
}) {
  const o = useQuery(siteStatsQuery(project, site, range, filters)).data
    ?.overview;
  const cells: [string, string][] = o
    ? [
        ["Sessions", count(o.sessions)],
        ["Session length", duration(o.duration_ms)],
        [
          "Pages / session",
          o.sessions ? (o.pageviews / o.sessions).toFixed(2) : "0",
        ],
        ["Bounced", `${Math.round(o.bounce_rate * 100)}%`],
      ]
    : [];
  return (
    <div className="grid min-h-[46px] grid-cols-2 gap-3 sm:grid-cols-4">
      {cells.map(([label, value]) => (
        <div key={label}>
          <span className="block text-sm text-sec">{label}</span>
          <b className="text-md font-semibold tabular-nums">{value}</b>
        </div>
      ))}
    </div>
  );
}

function Row({
  session: x,
  days,
  open,
  onToggle,
  project,
  site,
}: {
  session: SiteSession;
  days: boolean;
  open: boolean;
  onToggle: () => void;
  project: string;
  site: string;
}) {
  const where = x.city || (x.country ? country(x.country) : "");
  return (
    <li className="border-b border-soft">
      <button
        type="button"
        aria-expanded={open}
        onClick={onToggle}
        className="grid h-10 w-full grid-cols-[44px_minmax(0,1fr)_minmax(0,1.3fr)_28px_60px] items-center gap-2 px-1.5 text-left hover:bg-hover sm:gap-2.5 aria-expanded:bg-sel sm:grid-cols-[52px_minmax(110px,1fr)_minmax(0,1.6fr)_minmax(0,1fr)_54px_64px_96px]"
      >
        <span
          className="text-mut tabular-nums"
          title={`${day(iso(x.start))} ${clock(iso(x.start))}`}
        >
          {days ? day(iso(x.start)) : clock(iso(x.start))}
        </span>
        <span className="truncate" title={x.country && country(x.country)}>
          {where || <span className="text-mut">Unknown</span>}
        </span>
        <span className="truncate font-mono text-xs">
          {x.entry}
          {x.pages > 1 && x.exit !== x.entry && (
            <>
              {" "}
              <span className="text-mut">→</span> {x.exit}
            </>
          )}
        </span>
        <span className="hidden truncate text-mut sm:block">
          {[x.referrer || x.channel || "Direct", x.browser]
            .filter(Boolean)
            .join(" · ")}
        </span>
        <span className="text-right tabular-nums">{x.pages}</span>
        <span className="text-right tabular-nums">
          {elapsed(x.end - x.start)}
        </span>
        <span className="hidden justify-end gap-1 sm:flex">
          {x.goal && <Tag className="border-ok-edge text-ok">goal</Tag>}
          {(x.slowest_byte_ms ?? 0) >= slowByte && (
            <Tag className="border-warn-edge text-warn">slow</Tag>
          )}
          {x.errors > 0 && (
            <Tag className="border-fail-edge text-fail">error</Tag>
          )}
          {x.replay && <Tag className="border-info-bg text-info">▶</Tag>}
        </span>
      </button>
      {open && <Detail session={x} project={project} site={site} />}
    </li>
  );
}

function Tag({
  className,
  children,
}: {
  className: string;
  children: React.ReactNode;
}) {
  return (
    <span className={`rounded-tag border px-1 text-tag ${className}`}>
      {children}
    </span>
  );
}

/** A session's events in order beside who it was. */
function Detail({
  session: x,
  project,
  site,
}: {
  session: SiteSession;
  project: string;
  site: string;
}) {
  const org = useOrg();
  const { data, error } = useQuery(siteSessionQuery(project, site, x.id));
  const facts: [string, string][] = [
    ["Started", `${day(iso(x.start))} ${clock(iso(x.start))}`],
    [
      "Where",
      [x.city, x.region, x.country && country(x.country)]
        .filter(Boolean)
        .join(", ") || "Unknown",
    ],
    ["Device", [x.device, x.screen].filter(Boolean).join(" · ") || "Unknown"],
    ["Browser", [x.browser, x.os].filter(Boolean).join(" on ") || "Unknown"],
    ["Source", x.referrer || x.channel || "Direct"],
  ];
  return (
    <div className="grid gap-4 bg-panel px-3 py-3 sm:grid-cols-[minmax(0,1fr)_260px]">
      <div className="min-w-0 text-xs">
        {error && <ErrorBlock error={error} />}
        {!data && !error && <p className="text-mut">Loading…</p>}
        {(data?.events ?? []).map((e, i) => (
          <div
            // Events have no ID; the list is replaced whole.
            key={i}
            className="grid grid-cols-[64px_minmax(0,1fr)] gap-2.5 py-0.5 sm:grid-cols-[64px_minmax(0,1fr)_auto]"
          >
            <span className="text-mut tabular-nums">
              +{elapsed(e.at - x.start)}
            </span>
            <span className="min-w-0 truncate">
              {e.kind === "pageview" && (
                <>
                  Page view <span className="font-mono">{e.path}</span>
                </>
              )}
              {e.kind === "event" && (
                <>
                  Event <span className="font-mono text-info">{e.name}</span>{" "}
                  {e.props && (
                    <span className="font-mono text-mut">{props(e.props)}</span>
                  )}
                </>
              )}
              {e.kind === "outbound" && (
                <>
                  Left for <span className="font-mono">{e.name}</span>
                </>
              )}
              {e.kind === "error" && (
                <span className="text-fail">
                  {e.name || "Error"}{" "}
                  <span className="text-mut">{e.props}</span>
                </span>
              )}
            </span>
            <span
              className={`col-start-2 tabular-nums sm:col-start-auto sm:text-right ${(e.first_byte_ms ?? 0) >= slowByte ? "text-warn" : "text-mut"}`}
            >
              {e.first_byte_ms
                ? `${count(e.first_byte_ms)} ms${e.server ? ` from ${e.server}` : ""}`
                : ""}
              {e.release && <span className="text-mut"> · {e.release}</span>}
            </span>
          </div>
        ))}
      </div>
      <div className="text-xs">
        {facts.map(([k, v]) => (
          <div
            key={k}
            className="flex justify-between gap-2.5 border-b border-soft py-1"
          >
            <span className="text-mut">{k}</span>
            <span className="truncate text-right">{v}</span>
          </div>
        ))}
        {x.replay && (
          <Link
            to="/$org/analytics/$project/$site/replays/$replay"
            params={{ org, project, site, replay: x.replay }}
            className="btn sm mt-2"
          >
            Watch replay
          </Link>
        )}
      </div>
    </div>
  );
}

/** An event's properties as key=value pairs. */
function props(json: string) {
  try {
    return Object.entries(JSON.parse(json) as Record<string, unknown>)
      .map(([k, v]) => `${k}=${String(v)}`)
      .join(" ");
  } catch {
    return json;
  }
}
