import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { lazy, Suspense, useState } from "react";
import { useCanDeploy } from "../../data/queries";
import { useOrg } from "../../shell/location";
import { clock, day } from "../../ui/format";
import { Act } from "../../ui/kit";
import {
  type ReleaseCounts,
  type Site,
  type SiteRelease,
  type SiteReleases,
  siteReleasesQuery,
} from "./data";
import { count, delta, points } from "./parts";

// What each release did to the site's visits (ADR 0119): the newest
// release's verdict above the numbers, with Roll back when it looks
// worse, and the latest releases in a table under the chart. Each sets
// the time after a release against as long a time before it.

const RollBack = lazy(() => import("./RollBack"));

/** The site's releases, for the strip and the table; one request. */
export const useSiteReleases = (project: string, site: string) =>
  useQuery(siteReleasesQuery(project, site)).data;

type Change = NonNullable<SiteRelease["changes"]>[number];
type Metric = Change["metric"];

/** What changed, in words: "pages load slower (LCP 1.6 s → 2.3 s)". */
const said: Record<
  Metric,
  (worse: boolean, b: ReleaseCounts, a: ReleaseCounts) => string
> = {
  bounce_rate: (worse, b, a) =>
    `${worse ? "more" : "fewer"} visits bounce (${percent(b.bounce_rate)} → ${percent(a.bounce_rate)})`,
  goal_rate: (worse, b, a) =>
    `${worse ? "fewer" : "more"} visitors reach a goal (${percent(b.goal_rate)} → ${percent(a.goal_rate)})`,
  lcp: (worse, b, a) =>
    `pages load ${worse ? "slower" : "faster"} (LCP ${seconds(b.lcp_ms)} → ${seconds(a.lcp_ms)})`,
};

const head: Record<SiteRelease["verdict"], string> = {
  worse: "Looks worse.",
  better: "Looks better.",
  mixed: "Mixed.",
  same: "No clear change.",
  early: "Too early to tell.",
};

const tone: Record<SiteRelease["verdict"], string> = {
  worse: "text-warn-text",
  better: "text-ok",
  mixed: "text-warn-text",
  same: "text-mut",
  early: "text-mut",
};

const word: Record<SiteRelease["verdict"], string> = {
  worse: "Worse",
  better: "Better",
  mixed: "Mixed",
  same: "About the same",
  early: "Too early",
};

const percent = (r: number) => `${(r * 100).toFixed(1)}%`;
const seconds = (ms: number) =>
  ms < 0
    ? "n/a"
    : ms < 1000
      ? `${Math.round(ms)} ms`
      : `${(ms / 1000).toFixed(1)} s`;

/** "9 h", "40 min", "7 days": a window's length. */
function span(ms: number) {
  const m = Math.round(ms / 60_000);
  if (m < 60) return `${Math.max(1, m)} min`;
  const h = Math.round(m / 60);
  return h < 48 ? `${h} h` : `${Math.round(h / 24)} days`;
}

/** "today 14:02", "Nov 23". */
function shipped(iso: string) {
  const d = new Date(iso);
  const today = new Date().toDateString() === d.toDateString();
  return today ? `today ${clock(iso)}` : `${day(iso)} ${clock(iso)}`;
}

/** The release's name: r214 and its commit's first line, if any. */
function Name({ r }: { r: SiteRelease }) {
  return (
    <span className="min-w-0 truncate">
      <span className="font-mono text-fg">r{r.number}</span>
      {r.message && <span className="text-sec"> {r.message}</span>}
      {r.source === "rollback" && <span className="text-sec"> rollback</span>}
    </span>
  );
}

/** The verdict as a sentence: what changed past chance, and visitors. */
function sentence(r: SiteRelease) {
  const { before: b, after: a } = r;
  const clause = (c: Change) => said[c.metric](c.worse, b, a);
  const worse = (r.changes ?? []).filter((c) => c.worse).map(clause);
  const better = (r.changes ?? []).filter((c) => !c.worse).map(clause);
  let text = "";
  if (r.verdict === "early") {
    text = `${count(a.sessions)} ${a.sessions === 1 ? "session" : "sessions"} since and ${count(b.sessions)} before; a verdict needs 30 on each side.`;
  } else if (r.verdict === "same") {
    text = "Bounce rate, page load and goal rate moved within chance.";
  } else {
    const parts = [worse.join(" and "), better.join(" and ")].filter(Boolean);
    text = `${parts.join(", but ")}.`;
    text = text.charAt(0).toUpperCase() + text.slice(1);
  }
  const visitors = delta(a.visitors, b.visitors);
  if (r.verdict !== "early" && visitors) {
    text += ` Visitors ${visitors.text}.`;
  }
  return text;
}

/**
 * The newest release's verdict, while it is a week old at most: above
 * the numbers, since it says what to do. Roll back stands next to a
 * worse or mixed one when the release still serves and the reader may
 * deploy.
 */
export function ReleaseVerdict({
  project,
  site,
}: {
  project: string;
  site: Site;
}) {
  const data = useSiteReleases(project, site.name);
  const org = useOrg();
  // The service and environment the verdict compared, from its own answer:
  // Roll back acts on them, not on what the site record says now.
  const environment = data?.environment ?? site.environment;
  const mayDeploy = useCanDeploy({ project, environment });
  const [rolling, setRolling] = useState(false);
  const [r, previous] = data?.releases ?? [];
  if (!data?.store_online || !r || !data.service) return null;
  if (Date.now() - Date.parse(r.at) > 7 * 86_400_000) return null;
  const ref = { project, environment, service: data.service };
  const bad = r.verdict === "worse" || r.verdict === "mixed";
  const canRollBack = bad && r.active && mayDeploy && previous !== undefined;
  return (
    <section
      aria-label="The latest release"
      className={`flex flex-col gap-1 rounded-ctl border px-3 py-2 ${bad ? "border-warn/40" : "border-line"}`}
    >
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <Name r={r} />
        {r.commit && (
          <span className="font-mono text-xs text-mut">
            {r.commit.slice(0, 7)}
          </span>
        )}
        <span className="text-xs text-mut">
          {shipped(r.at)} · {span(r.window_ms)} vs the {span(r.window_ms)}{" "}
          before
        </span>
        <span className="flex-1" />
        {canRollBack && !rolling && (
          <Act
            small
            danger
            cli={`dock rollback ${previous.number} -p ${project} -s ${data.service} -e ${environment}`}
            onClick={() => setRolling(true)}
          >
            Roll back to r{previous.number}
          </Act>
        )}
      </div>
      <p className="text-sm text-sec">
        <b className={`font-semibold ${tone[r.verdict]}`}>{head[r.verdict]}</b>{" "}
        {sentence(r)}
        {bad && (
          <>
            {" "}
            Errors since are on the service's{" "}
            <Link
              to="/$org/$project/$environment/$service/errors"
              params={{ org, ...ref }}
            >
              Errors tab
            </Link>
            .
          </>
        )}
      </p>
      {rolling && previous && (
        <Suspense fallback={null}>
          <RollBack
            serviceRef={ref}
            to={previous.number}
            onDone={() => setRolling(false)}
          />
        </Suspense>
      )}
    </section>
  );
}

/**
 * The latest releases, each one's after against its before: changes
 * past chance in colour, the rest quiet.
 */
export function ReleasesTable({
  project,
  site,
}: {
  project: string;
  site: Site;
}) {
  const data = useSiteReleases(project, site.name);
  if (!data?.releases?.length) return null;
  return (
    <section aria-labelledby="releases" className="flex flex-col gap-2">
      <div className="flex flex-wrap items-baseline gap-x-3">
        <h3 id="releases" className="font-medium">
          Releases
        </h3>
        <span className="text-xs text-mut">
          The time after each release against as long before it, up to a week
        </span>
      </div>
      {!data.store_online && (
        <p className="text-warn-text">{data.store_error}</p>
      )}
      <div className="overflow-x-auto">
        <table className="w-full text-sm tabular-nums">
          <thead>
            <tr className="text-left text-xs text-mut">
              <th className="py-1 pr-3 font-normal">Release</th>
              <th className="py-1 pr-3 font-normal">Shipped</th>
              <th className="py-1 pr-3 text-right font-normal">Visitors</th>
              <th className="py-1 pr-3 text-right font-normal">Bounce</th>
              <th className="py-1 pr-3 text-right font-normal">LCP p75</th>
              {data.goals && (
                <th className="py-1 pr-3 text-right font-normal">Goal rate</th>
              )}
              <th className="py-1 text-right font-normal">Verdict</th>
            </tr>
          </thead>
          <tbody>
            {(data.releases ?? []).map((r) => (
              <Row key={r.number} r={r} data={data} />
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}

function Row({ r, data }: { r: SiteRelease; data: SiteReleases }) {
  const { before: b, after: a } = r;
  const known = data.store_online && r.verdict !== "early";
  /** A clear change's colour, quiet otherwise. */
  const shade = (m: Metric) => {
    const c = (r.changes ?? []).find((x) => x.metric === m);
    return c ? (c.worse ? "text-fail" : "text-ok") : "text-mut";
  };
  const visitors = delta(a.visitors, b.visitors);
  const lcp =
    b.lcp_ms < 0 && a.lcp_ms < 0
      ? "n/a"
      : `${seconds(b.lcp_ms)} → ${seconds(a.lcp_ms)}`;
  return (
    <tr className="border-t border-soft">
      <td className="max-w-[320px] py-1.5 pr-3">
        <div className="flex">
          <Name r={r} />
        </div>
      </td>
      <td className="py-1.5 pr-3 whitespace-nowrap text-mut">
        {shipped(r.at)}
      </td>
      <td className="py-1.5 pr-3 text-right text-mut">
        {known ? (visitors?.text ?? count(a.visitors)) : "n/a"}
      </td>
      <td className={`py-1.5 pr-3 text-right ${shade("bounce_rate")}`}>
        {known ? points(a.bounce_rate, b.bounce_rate).text : "n/a"}
      </td>
      <td
        className={`py-1.5 pr-3 text-right whitespace-nowrap ${shade("lcp")}`}
      >
        {known ? lcp : "n/a"}
      </td>
      {data.goals && (
        <td className={`py-1.5 pr-3 text-right ${shade("goal_rate")}`}>
          {known ? points(a.goal_rate, b.goal_rate).text : "n/a"}
        </td>
      )}
      <td className={`py-1.5 text-right whitespace-nowrap ${tone[r.verdict]}`}>
        {word[r.verdict]}
      </td>
    </tr>
  );
}
