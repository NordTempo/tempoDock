import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import type { Outgoing, OutgoingHost } from "../../data/outgoing";
import { tracesQuery } from "../../data/traces";
import type { Release, ServiceRef } from "../../data/types";
import { useOrg } from "../../shell/location";
import { clockSec } from "../../ui/format";
import { Panel, SectionHead } from "../../ui/kit";
import { wentLive } from "../service/releaseMarkers";
import { TracingOff } from "../traces/TracingOff";
import { aroundRelease, type Span } from "./signals";
import { msText, rateText, timeText } from "./useSignals";

const hour = 3_600_000;
const shownHosts = 10;
/** Counts go back 30 days, so an older release can't tell a new host from a rare one. */
const newFor = 14 * 24 * hour;
const to = "/$org/$project/$environment/$service/monitor/outgoing";

const count = (n: number) => n.toLocaleString("en-US");

/** Why there is nothing to show, for a service whose requests Dock can't see. */
export function OutgoingUnseen({ outgoing }: { outgoing: Outgoing }) {
  switch (outgoing.tracing) {
    case "off":
      return <TracingOff what="Outgoing requests" />;
    case "elsewhere":
      return (
        <p className="text-mut">
          Dock can't see what this service calls:{" "}
          <code>{outgoing.exports_elsewhere}</code> sends the app's traces
          somewhere else.
        </p>
      );
    case "old_server":
      return (
        <p className="text-mut">
          This service's server runs an older Dock that doesn't count outgoing
          requests. They show here once it is updated.
        </p>
      );
    case "unreachable":
      return (
        <p className="text-mut">
          Dock can't see what this service calls: apps on its server can't send
          traces to Dock.
        </p>
      );
    default:
      return (
        <p className="text-mut">
          Dock sees the requests this app makes only when the app reports them.
          Add an OpenTelemetry SDK, or deploy again if it has one, and they show
          here, by host.{" "}
          <a
            href="https://github.com/NordTempo/tempoDock/blob/main/docs/guide/tracing.md"
            target="_blank"
            rel="noreferrer"
            className="btn sm ml-1"
          >
            How to add it
          </a>
        </p>
      );
  }
}

/** A host's first `whole` intervals as a line, its refused requests in amber. */
function HostLine({ host, whole }: { host: OutgoingHost; whole: number }) {
  const line = host.line.slice(0, whole);
  const refused = host.refused_line.slice(0, whole);
  if (line.length < 2) return null;
  const max = Math.max(1, ...line);
  const path = (values: number[]) =>
    `M${values.map((v, i) => `${i},${(1 - v / max) * 18 + 1}`).join("L")}`;
  const stroke = {
    fill: "none",
    stroke: "currentColor",
    strokeWidth: 1.25,
    strokeLinejoin: "round",
    vectorEffect: "non-scaling-stroke",
  } as const;
  return (
    <svg
      viewBox={`0 0 ${line.length - 1} 20`}
      preserveAspectRatio="none"
      aria-hidden
      className="block h-5 w-[118px]"
    >
      <path d={path(line)} {...stroke} />
      {refused.some(Boolean) && (
        <path d={path(refused)} {...stroke} className="text-warn" />
      )}
    </svg>
  );
}

function Num({
  n,
  tone,
  className = "",
}: {
  n: number;
  tone?: "text-warn" | "text-fail";
  className?: string;
}) {
  return (
    <td
      className={`text-right ${n ? (tone ?? "") : "text-faint"} ${className}`}
    >
      {count(n)}
    </td>
  );
}

/**
 * The hosts a service called, most requested first. A host opens its own
 * page; one first called since the live release says so. `until` (ms) is
 * when the counts end.
 */
export function OutgoingHosts({
  outgoing: { since, line_seconds, hosts, other_hosts, counted_since },
  releases,
  until,
  params,
}: {
  outgoing: Outgoing;
  releases: Release[];
  until: number;
  params: ServiceRef;
}) {
  const org = useOrg();
  const [all, setAll] = useState(false);
  const [live] = wentLive(releases);
  const liveHour = live && Math.floor(live.t / hour) * hour;
  const isNew = (h: OutgoingHost) =>
    liveHour !== undefined &&
    liveHour > until - newFor &&
    counted_since !== undefined &&
    Date.parse(counted_since) < liveHour &&
    Date.parse(h.first_seen) >= liveHour;
  const whole = Math.floor((until - Date.parse(since)) / 1000 / line_seconds);
  const listed = all ? hosts : hosts.slice(0, shownHosts);
  const more = hosts.slice(listed.length);
  const sum = (pick: (h: OutgoingHost) => number) =>
    more.reduce((n, h) => n + pick(h), 0);
  return (
    <Panel>
      <table className="tabular-nums">
        <thead>
          <tr>
            <th>Host</th>
            <th className="text-right">Requests</th>
            <th className="max-lg:hidden">Per minute</th>
            <th className="text-right max-sm:hidden" title="Busiest per minute">
              Peak
            </th>
            <th className="text-right" title="Answered 429 or 403">
              Refused
            </th>
            <th
              className="text-right max-sm:hidden"
              title="Answered 5xx, or not at all"
            >
              Failed
            </th>
            <th className="text-right max-sm:hidden">p95</th>
          </tr>
        </thead>
        <tbody>
          {listed.map((h) => (
            <tr key={h.host} className="relative hover:bg-hover">
              <td className="w-full max-w-0 min-w-[120px] truncate font-mono max-sm:text-xs max-sm:wrap-anywhere max-sm:whitespace-normal">
                <Link
                  to={to}
                  params={{ org, ...params }}
                  search={{ host: h.host }}
                  className="no-underline after:absolute after:inset-0"
                >
                  {h.host}
                </Link>
                {live && isNew(h) && (
                  <span className="ml-2 font-sans text-xs text-mut">
                    new since r{live.release.number}
                  </span>
                )}
              </td>
              <Num n={h.requests} />
              <td className="align-middle max-lg:hidden">
                <HostLine host={h} whole={whole} />
              </td>
              <td className="text-right text-mut max-sm:hidden">
                {rateText(h.peak_per_minute)}
              </td>
              <Num n={h.refused} tone="text-warn" />
              <Num n={h.failed} tone="text-fail" className="max-sm:hidden" />
              <td className="text-right max-sm:hidden">{msText(h.p95_ms)}</td>
            </tr>
          ))}
          {more.length > 0 && (
            <tr>
              <td>
                <button
                  type="button"
                  className="btn sm"
                  onClick={() => setAll(true)}
                >
                  Show {more.length} more
                </button>
              </td>
              <Num n={sum((h) => h.requests)} />
              <td className="max-lg:hidden" />
              <td className="max-sm:hidden" />
              <Num n={sum((h) => h.refused)} tone="text-warn" />
              <Num
                n={sum((h) => h.failed)}
                tone="text-fail"
                className="max-sm:hidden"
              />
              <td className="max-sm:hidden" />
            </tr>
          )}
          {other_hosts && (
            <tr>
              <td className="text-mut">Other hosts</td>
              <Num n={other_hosts.requests} />
              <td className="max-lg:hidden" />
              <td className="max-sm:hidden" />
              <Num n={other_hosts.refused} tone="text-warn" />
              <Num
                n={other_hosts.failed}
                tone="text-fail"
                className="max-sm:hidden"
              />
              <td className="text-right max-sm:hidden">
                {msText(other_hosts.p95_ms)}
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </Panel>
  );
}

const answerText: Record<number, string> = {
  0: "no answer",
  401: "unauthorized",
  403: "forbidden",
  404: "not found",
  408: "timeout",
  429: "too many requests",
  500: "server error",
  502: "bad gateway",
  503: "unavailable",
  504: "gateway timeout",
};

const answerTone = (status: number) =>
  status === 429 || status === 403
    ? "text-warn"
    : status === 0 || status >= 500
      ? "text-fail"
      : "";

/** How often a service called before and since the newest release in view. */
function SinceRelease({
  outgoing: { points, resolution_seconds, counted_since },
  releases,
  span,
  now,
}: {
  outgoing: Outgoing;
  releases: Release[];
  span: Span;
  now: number;
}) {
  const [live] = wentLive(releases).filter(
    ({ t }) => t > span[0] && t < span[1],
  );
  if (!live || !counted_since) return null;
  const rates = aroundRelease(
    points,
    resolution_seconds * 1000,
    span,
    live.t,
    Date.parse(counted_since),
    now,
  );
  if (!rates) return null;
  return (
    <p>
      {rateText(rates.before)} a minute before r{live.release.number},{" "}
      {rateText(rates.since)} since.
    </p>
  );
}

/** The newest calls the host refused, each opening its trace. */
function LastRefused({
  serviceRef: ref,
  host,
  span: [from, to],
}: {
  serviceRef: ServiceRef;
  host: string;
  span: Span;
}) {
  const org = useOrg();
  const { data } = useQuery({
    ...tracesQuery(ref, {
      host,
      refused: true,
      limit: 5,
      since: new Date(from).toISOString(),
      until: new Date(to).toISOString(),
    }),
    placeholderData: keepPreviousData,
  });
  if (!data?.traces.length) return null;
  return (
    <section aria-labelledby="refused" className="mt-8">
      <SectionHead id="refused">Last refused</SectionHead>
      <Panel>
        <table className="tabular-nums">
          <tbody>
            {data.traces.map((t) => (
              <tr key={t.span} className="relative hover:bg-hover">
                <td className="text-mut">{clockSec(t.start)}</td>
                <td className="font-mono text-mut max-sm:hidden">{t.method}</td>
                <td className="w-full max-w-0 min-w-[100px] truncate font-mono">
                  <Link
                    to="/$org/$project/$environment/$service/monitor/traces/$trace"
                    params={{ org, ...ref, trace: t.trace }}
                    search={{ at: t.start }}
                    className="no-underline after:absolute after:inset-0"
                  >
                    {t.route}
                  </Link>
                </td>
                <td className="text-right text-warn">{t.http_status}</td>
                <td className="text-right">{msText(t.duration_ms)}</td>
                <td aria-hidden className="w-px text-right text-faint">
                  ›
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </Panel>
    </section>
  );
}

/**
 * What a service asked one host over `span`, and what the host answered,
 * with the counts read at `now`. Paths and answers are counted by the
 * hour: `hours` says which ones, where that is more than `span`.
 */
export function OutgoingHostPage({
  serviceRef: ref,
  host,
  outgoing,
  releases,
  span,
  now,
  hours,
}: {
  serviceRef: ServiceRef;
  host: string;
  outgoing: Outgoing;
  releases: Release[];
  span: Span;
  now: number;
  hours?: Span;
}) {
  const org = useOrg();
  const { paths, answers } = outgoing;
  return (
    <>
      <div className="grid gap-x-12 gap-y-6 lg:grid-cols-[minmax(0,5fr)_minmax(0,3fr)]">
        <Panel className="self-start">
          <table className="tabular-nums">
            <thead>
              <tr>
                <th>Method</th>
                <th>Path</th>
                <th className="text-right">Requests</th>
                <th className="text-right">Refused</th>
              </tr>
            </thead>
            <tbody>
              {paths.map((p) => (
                <tr key={`${p.method} ${p.path}`}>
                  <td className="font-mono text-mut">{p.method}</td>
                  <td
                    title={p.path}
                    className="w-full max-w-0 min-w-[100px] truncate font-mono max-sm:break-all max-sm:whitespace-normal"
                  >
                    {p.path}
                  </td>
                  <Num n={p.requests} />
                  <Num n={p.refused} tone="text-warn" />
                </tr>
              ))}
            </tbody>
          </table>
        </Panel>
        <Panel className="self-start">
          <table className="tabular-nums">
            <thead>
              <tr>
                <th>Answer</th>
                <th className="text-right">Requests</th>
              </tr>
            </thead>
            <tbody>
              {answers.map(({ status, requests }) => (
                <tr key={status}>
                  <td className={`w-full ${answerTone(status)}`}>
                    {status || ""} {answerText[status]}
                  </td>
                  <Num n={requests} />
                </tr>
              ))}
            </tbody>
          </table>
        </Panel>
      </div>
      {hours && (
        <p className="text-mut">
          Paths and answers are by the hour, {timeText(hours[0], hours)} to{" "}
          {hours[1] > now ? "now" : timeText(hours[1], hours)}.
        </p>
      )}
      <SinceRelease
        outgoing={outgoing}
        releases={releases}
        span={span}
        now={now}
      />
      {outgoing.totals.refused > 0 && (
        <LastRefused key={host} serviceRef={ref} host={host} span={span} />
      )}
      <p className="mt-3">
        <Link
          to="/$org/$project/$environment/$service/monitor/traces"
          params={{ org, ...ref }}
          search={{ host }}
          className="btn sm"
        >
          All traces of this host
        </Link>
      </p>
    </>
  );
}
