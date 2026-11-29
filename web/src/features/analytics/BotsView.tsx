import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { size } from "../../ui/format";
import { Fact, Facts, Panel } from "../../ui/kit";
import { type SiteBots, type StatsRange, siteBotsQuery } from "./data";
import { count } from "./parts";

// A site's Bots view (ADR 0116): who reads the site at Dock's proxy, by
// bot and company, crawlers that never run the script included, and the
// page loads left out of the site's visits, by why. The site's filters
// don't apply: bots keep no pages or sources.

type BotRequests = NonNullable<SiteBots["requests"]>[number];
type LeftOut = NonNullable<SiteBots["left_out"]>[number];
type Day = NonNullable<SiteBots["request_days"]>[number];
type Kind = BotRequests["bot"]["kind"];

/** The kinds' groups, as the tabs over the table show them. */
const groups: [label: string, kinds: Kind[]][] = [
  ["All", []],
  ["AI", ["ai-training", "ai-search", "ai-agent"]],
  ["Search", ["search"]],
  ["Link previews", ["preview"]],
  ["SEO", ["seo"]],
  ["Monitoring", ["monitor"]],
  ["Scanners", ["scanner"]],
  ["Tools", ["client", "automation", "other"]],
];

/** What a kind of bot does, in a word or two. */
const kindWords: Record<Kind, string> = {
  "ai-training": "AI training",
  "ai-search": "AI search",
  "ai-agent": "For a person",
  search: "Search",
  seo: "SEO",
  preview: "Link preview",
  monitor: "Monitoring",
  scanner: "Scanner",
  automation: "Automated browser",
  client: "HTTP client",
  other: "Unnamed",
};

/** Why a page load was left out, as the table says it. */
const reasonWords: Record<LeftOut["reason"], string> = {
  user_agent: "Bot user agent",
  automation: "Automated browser",
  headers: "Missing browser headers",
  signs: "Signs of automation",
  network: "Scanner network",
  hosting: "Hosting network and signs",
};

const isAI = (k: Kind) => k.startsWith("ai-");

export function BotsView({
  project,
  site,
  range,
}: {
  project: string;
  site: string;
  range: StatsRange;
}) {
  const { data, error } = useQuery(siteBotsQuery(project, site, range));
  const [group, setGroup] = useState(0);
  const requests = data?.requests ?? [];
  const days = data?.request_days ?? [];
  const leftOut = data?.left_out ?? [];
  const totals = useMemo(
    () => ({
      requests: days.reduce((n, d) => n + d.requests, 0),
      bots: requests.reduce((n, r) => n + r.requests, 0),
      ai: requests
        .filter((r) => isAI(r.bot.kind))
        .reduce((n, r) => n + r.requests, 0),
      left: leftOut.reduce((n, r) => n + r.hits, 0),
    }),
    [days, requests, leftOut],
  );
  if (!data) {
    return <p className="text-mut">{error ? error.message : "Loading…"}</p>;
  }
  const kinds = groups[group]?.[1] ?? [];
  const rows = requests.filter(
    (r) => kinds.length === 0 || kinds.includes(r.bot.kind),
  );
  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <Facts>
          <Fact label="Requests from bots">{count(totals.bots)}</Fact>
          <Fact label="Share of requests">
            {totals.requests > 0
              ? `${Math.round((totals.bots / totals.requests) * 100)}%`
              : "—"}
          </Fact>
          <Fact label="From AI companies">{count(totals.ai)}</Fact>
          <Fact label="Left out of visits">{count(totals.left)}</Fact>
        </Facts>
        <p className="text-xs text-mut">
          Dock serves the site, so it counts bots at its proxy, crawlers that
          never run the script included. None of them reach the site's visits.
        </p>
      </div>

      <RequestDays days={days} />

      <section aria-labelledby="readers" className="flex flex-col gap-1.5">
        <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
          <h3 id="readers" className="text-sm font-semibold">
            Who reads the site
          </h3>
          <div
            role="tablist"
            aria-label="What bots do"
            className="flex flex-wrap gap-3 text-xs"
            onKeyDown={(e) => {
              const last = groups.length - 1;
              let next: number;
              switch (e.key) {
                case "ArrowRight":
                  next = group === last ? 0 : group + 1;
                  break;
                case "ArrowLeft":
                  next = group === 0 ? last : group - 1;
                  break;
                case "Home":
                  next = 0;
                  break;
                case "End":
                  next = last;
                  break;
                default:
                  return;
              }
              e.preventDefault();
              setGroup(next);
              document.getElementById(`bots-tab-${next}`)?.focus();
            }}
          >
            {groups.map(([label], i) => (
              <button
                key={label}
                id={`bots-tab-${i}`}
                type="button"
                role="tab"
                aria-selected={i === group}
                aria-controls="bots-readers"
                tabIndex={i === group ? 0 : -1}
                onClick={() => setGroup(i)}
                className="min-h-[24px] text-mut aria-selected:text-fg aria-selected:underline aria-selected:underline-offset-4"
              >
                {label}
              </button>
            ))}
          </div>
        </div>
        <div
          id="bots-readers"
          role="tabpanel"
          aria-labelledby={`bots-tab-${group}`}
        >
          <Readers rows={rows} />
        </div>
      </section>

      <section aria-labelledby="left-out" className="flex flex-col gap-1.5">
        <h3 id="left-out" className="text-sm font-semibold">
          Left out of visits
        </h3>
        <p className="text-xs text-mut">
          Page loads that ran the script but came from a bot. Only how many is
          kept, per day.
        </p>
        {data.store_online ? (
          <LeftOutTable rows={leftOut} />
        ) : (
          <p className="text-mut">{data.store_error}</p>
        )}
      </section>
      <p className="text-xs text-faint">
        Networks:{" "}
        <a href="https://db-ip.com" target="_blank" rel="noreferrer">
          IP to ASN by DB-IP
        </a>{" "}
        (CC BY 4.0).
      </p>
    </div>
  );
}

/** Each bot's requests, a bar behind each by its share. */
function Readers({ rows }: { rows: BotRequests[] }) {
  const most = Math.max(1, ...rows.map((r) => r.requests));
  return (
    <Panel>
      <table className="tabular-nums">
        <thead>
          <tr>
            <th>Bot</th>
            <th>Does</th>
            <th className="w-24 text-right">Requests</th>
            <th className="w-20 text-right">Sent</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.bot.id}>
              <td className="relative max-w-0 truncate">
                <span
                  className="absolute inset-y-1 left-0 rounded-xs bg-info/8"
                  style={{ width: `${(r.requests / most) * 100}%` }}
                />
                <span className="relative">
                  {r.bot.name}
                  {r.bot.operator && (
                    <span className="text-mut"> · {r.bot.operator}</span>
                  )}
                </span>
              </td>
              <td className="whitespace-nowrap text-mut">
                {kindWords[r.bot.kind]}
              </td>
              <td className="text-right">{count(r.requests)}</td>
              <td className="text-right text-mut">{size(r.bytes)}</td>
            </tr>
          ))}
          {rows.length === 0 && (
            <tr>
              <td colSpan={4} className="text-mut">
                None in this range.
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </Panel>
  );
}

/** The left-out page loads, by bot or network and reason. */
function LeftOutTable({ rows }: { rows: LeftOut[] }) {
  const most = Math.max(1, ...rows.map((r) => r.hits));
  return (
    <Panel>
      <table className="tabular-nums">
        <thead>
          <tr>
            <th>From</th>
            <th>Why</th>
            <th className="w-24 text-right">Page loads</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={`${r.bot?.id}:${r.network?.id}:${r.reason}`}>
              <td className="relative max-w-0 truncate">
                <span
                  className="absolute inset-y-1 left-0 rounded-xs bg-warn/10"
                  style={{ width: `${(r.hits / most) * 100}%` }}
                />
                <span className="relative">
                  {r.bot?.name ?? r.network?.name ?? "Browser-like"}
                  {r.bot?.operator && (
                    <span className="text-mut"> · {r.bot.operator}</span>
                  )}
                </span>
              </td>
              <td className="whitespace-nowrap text-mut">
                {reasonWords[r.reason]}
              </td>
              <td className="text-right">{count(r.hits)}</td>
            </tr>
          ))}
          {rows.length === 0 && (
            <tr>
              <td colSpan={3} className="text-mut">
                None in this range.
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </Panel>
  );
}

/** Requests per day at the proxy: people below, bots on top. */
function RequestDays({ days }: { days: Day[] }) {
  if (days.length === 0) return null;
  const most = Math.max(1, ...days.map((d) => d.requests));
  const w = 100 / days.length;
  return (
    <section aria-labelledby="per-day" className="flex flex-col gap-1.5">
      <div className="flex items-baseline gap-4">
        <h3 id="per-day" className="text-sm font-semibold">
          Requests per day
        </h3>
        <span className="flex gap-3 text-xs text-mut">
          <span>
            <i className="mr-1 inline-block size-2 rounded-xs bg-info/60" />
            people
          </span>
          <span>
            <i className="mr-1 inline-block size-2 rounded-xs bg-warn/70" />
            bots
          </span>
        </span>
      </div>
      <svg
        viewBox="0 0 100 40"
        preserveAspectRatio="none"
        className="h-36 w-full"
        role="img"
        aria-label="Requests per day, people and bots"
      >
        {days.map((d, i) => {
          const people = Math.max(0, d.requests - d.bots);
          const hp = (people / most) * 40;
          const hb = (d.bots / most) * 40;
          return (
            <g key={d.day}>
              <title>
                {`${new Date(d.day).toLocaleDateString("en-GB", { day: "numeric", month: "short", timeZone: "UTC" })}: ${count(people)} from people, ${count(d.bots)} from bots`}
              </title>
              <rect
                x={i * w + w * 0.1}
                width={w * 0.8}
                y={40 - hp}
                height={hp}
                className="fill-info/60"
              />
              <rect
                x={i * w + w * 0.1}
                width={w * 0.8}
                y={40 - hp - hb}
                height={hb}
                className="fill-warn/70"
              />
            </g>
          );
        })}
      </svg>
    </section>
  );
}
