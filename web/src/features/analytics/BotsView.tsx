import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useOrg } from "../../shell/location";
import { size } from "../../ui/format";
import { ErrorText, Fact, Facts, Panel } from "../../ui/kit";
import { shellQuote } from "../../ui/shellQuote";
import {
  type Site,
  type SiteBots,
  type StatsRange,
  siteBotsQuery,
  useUpdateSite,
} from "./data";
import { count } from "./parts";

// A site's Bots view (ADR 0116): who reads the site at Dock's proxy, by
// bot and company, crawlers that never run the script included, and the
// page loads left out of the site's visits, by why. The site's filters
// don't apply: bots keep no pages or sources. Its crawler rules (ADR
// 0123) allow, slow or block bots at the proxy, by kind or company.

type BotRequests = NonNullable<SiteBots["requests"]>[number];
type LeftOut = NonNullable<SiteBots["left_out"]>[number];
type Day = NonNullable<SiteBots["request_days"]>[number];
type Kind = BotRequests["bot"]["kind"];
type Action = BotRequests["action"];
/** A site's crawler rules: a kind or a company to an action. */
type Rules = NonNullable<Site["settings"]["crawlers"]>;

const actions: [Action, string][] = [
  ["allow", "Allow"],
  ["slow", "Slow"],
  ["block", "Block"],
];

/** The kinds rules name, in the order the panel lists them, by name. */
const ruleKinds: [Kind, string][] = [
  ["ai-training", "AI training"],
  ["ai-search", "AI search"],
  ["ai-agent", "AI agents"],
  ["search", "Search"],
  ["seo", "SEO"],
  ["preview", "Link previews"],
  ["monitor", "Monitoring"],
  ["scanner", "Scanners"],
  ["automation", "Automated browsers"],
  ["client", "HTTP clients"],
];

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
  rate: "Too many pages a minute",
};

const isAI = (k: Kind) => k.startsWith("ai-");

export function BotsView({
  project,
  site,
  range,
  rules,
  canEdit,
}: {
  project: string;
  site: string;
  range: StatsRange;
  /** The site's crawler rules, its own or the defaults. */
  rules: Rules;
  canEdit: boolean;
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
      refused: requests.reduce((n, r) => n + r.refused, 0),
      slowed: requests.reduce((n, r) => n + r.slowed, 0),
      // What the refused requests would have taken, at the bytes per
      // request the bot was served.
      saved: requests.reduce((n, r) => {
        const served = r.requests - r.refused - r.slowed;
        return served > 0 ? n + (r.refused * r.bytes) / served : n;
      }, 0),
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
          <Fact label="Refused at the proxy">{count(totals.refused)}</Fact>
          <Fact label="Slowed down">{count(totals.slowed)}</Fact>
          {totals.saved > 0 && (
            <Fact label="Bandwidth saved">{size(totals.saved)}</Fact>
          )}
        </Facts>
        <p className="text-xs text-mut">
          Dock serves the site, so it counts bots at its proxy, crawlers that
          never run the script included. None of them reach the site's visits.
        </p>
      </div>

      <CrawlerRules
        project={project}
        site={site}
        rules={rules}
        requests={requests}
        companies={data.companies ?? []}
        canEdit={canEdit}
      />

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
            <th className="w-32 text-right">At the proxy</th>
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
              <td className="whitespace-nowrap text-right">
                <ProxyCell row={r} />
              </td>
            </tr>
          ))}
          {rows.length === 0 && (
            <tr>
              <td colSpan={5} className="text-mut">
                None in this range.
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </Panel>
  );
}

/** What the proxy does with a bot now, and did in the range. */
function ProxyCell({ row }: { row: BotRequests }) {
  const done = [
    row.refused > 0 && `${count(row.refused)} refused`,
    row.slowed > 0 && `${count(row.slowed)} slowed`,
  ].filter(Boolean);
  const now =
    row.action === "block"
      ? "Blocked"
      : row.action === "slow"
        ? "Slowed"
        : done.length > 0
          ? "Allowed"
          : "";
  return (
    <>
      <span className={row.action === "allow" ? "text-mut" : "text-warn"}>
        {now}
      </span>
      {done.length > 0 && (
        <span className="text-mut"> · {done.join(", ")}</span>
      )}
    </>
  );
}

/**
 * The site's crawler rules: one row per kind of bot, then the companies
 * with a rule of their own, which wins over their bots' kind's. A change
 * applies at the proxy at once.
 */
function CrawlerRules({
  project,
  site,
  rules,
  requests,
  companies: known,
  canEdit,
}: {
  project: string;
  site: string;
  rules: Rules;
  requests: BotRequests[];
  /** Every company rules can name. */
  companies: string[];
  canEdit: boolean;
}) {
  const org = useOrg();
  const update = useUpdateSite();
  const save = (next: Rules) =>
    update.mutate({ project, site, change: { settings: { crawlers: next } } });
  const set = (key: string, action: Action) =>
    save({ ...rules, [key]: action });
  const drop = (key: string) => {
    const { [key]: _, ...rest } = rules;
    save(rest);
  };
  const companies = Object.keys(rules)
    .filter((k) => !ruleKinds.some(([kind]) => kind === k))
    .sort();
  // The range's companies first, then the rest Dock knows.
  const seen = new Set(requests.map((r) => r.bot.operator ?? ""));
  const choices = known
    .filter((c) => !(c in rules))
    .sort((a, b) => Number(seen.has(b)) - Number(seen.has(a)));
  /** What the range's bots of a kind or company were, and what was done. */
  const summary = (match: (r: BotRequests) => boolean) => {
    const rows = requests.filter(match);
    const refused = rows.reduce((n, r) => n + r.refused, 0);
    const slowed = rows.reduce((n, r) => n + r.slowed, 0);
    const names = rows.map((r) => r.bot.name);
    return {
      names:
        names.length > 3
          ? `${names.slice(0, 3).join(", ")} +${names.length - 3}`
          : names.join(", "),
      done: [
        refused > 0 && `${count(refused)} refused`,
        slowed > 0 && `${count(slowed)} slowed`,
      ]
        .filter(Boolean)
        .join(", "),
    };
  };
  const row = (
    key: string,
    label: string,
    action: Action,
    match: (r: BotRequests) => boolean,
    company: boolean,
  ) => {
    const s = summary(match);
    return (
      <tr key={key}>
        <td className="max-w-0 truncate">
          {label}
          {s.names && (
            <span className="hidden text-mut sm:inline"> · {s.names}</span>
          )}
        </td>
        <td className="whitespace-nowrap text-right text-mut">{s.done}</td>
        <td className="w-48 whitespace-nowrap text-right">
          {canEdit ? (
            <span className="seg">
              {actions.map(([a, word]) => (
                <button
                  key={a}
                  type="button"
                  aria-pressed={a === action}
                  aria-label={`${word} ${label}`}
                  disabled={update.isPending}
                  onClick={() => a !== action && set(key, a)}
                >
                  {word}
                </button>
              ))}
              {company && (
                <button
                  type="button"
                  aria-label={`Remove ${label}'s rule`}
                  disabled={update.isPending}
                  onClick={() => drop(key)}
                >
                  ×
                </button>
              )}
            </span>
          ) : (
            <span className={action === "allow" ? "text-mut" : "text-warn"}>
              {actions.find(([a]) => a === action)?.[1]}
            </span>
          )}
        </td>
      </tr>
    );
  };
  return (
    <section aria-labelledby="rules" className="flex flex-col gap-1.5">
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <h3 id="rules" className="text-sm font-semibold">
          At the proxy
        </h3>
        <span className="text-xs text-mut">
          Slow: 60 requests a minute per server, then 429. Block: 403,
          robots.txt still served.
        </span>
      </div>
      <Panel>
        <table className="tabular-nums">
          <tbody>
            {ruleKinds.map(([k, label]) =>
              row(
                k,
                label,
                (rules[k] as Action | undefined) ?? "allow",
                (r) => r.bot.kind === k,
                false,
              ),
            )}
            {companies.map((c) =>
              row(
                c,
                c,
                (rules[c] as Action | undefined) ?? "allow",
                (r) => r.bot.operator === c,
                true,
              ),
            )}
          </tbody>
        </table>
      </Panel>
      {canEdit && choices.length > 0 && (
        <label className="flex items-center gap-2 text-xs text-mut">
          A rule for one company
          <select
            value=""
            disabled={update.isPending}
            onChange={(e) => e.target.value && set(e.target.value, "block")}
          >
            <option value="">Choose…</option>
            {choices.map((c) => (
              <option key={c} value={c}>
                {c}
              </option>
            ))}
          </select>
        </label>
      )}
      <ErrorText error={update.error} />
      <p className="font-mono text-xs text-faint">
        {`dock analytics site set ${shellQuote(site)} --org ${shellQuote(org)} -p ${shellQuote(project)} --crawler ai-training=block`}
      </p>
    </section>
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
