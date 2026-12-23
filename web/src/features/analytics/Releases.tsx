import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { clock, day } from "../../ui/format";
import { Button } from "../../ui/kit";
import {
  type Site,
  type SiteRelease,
  type SiteReleases,
  siteReleasesQuery,
} from "./data";
import { count, delta, points } from "./parts";

type Change = NonNullable<SiteRelease["changes"]>[number];
type Metric = Change["metric"];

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

const seconds = (ms: number) =>
  ms < 0
    ? "n/a"
    : ms < 1000
      ? `${Math.round(ms)} ms`
      : `${(ms / 1000).toFixed(1)} s`;

function shipped(iso: string) {
  const d = new Date(iso);
  const today = new Date().toDateString() === d.toDateString();
  return today ? `today ${clock(iso)}` : `${day(iso)} ${clock(iso)}`;
}

function Name({ r }: { r: SiteRelease }) {
  return (
    <span className="min-w-0 truncate">
      <span className="font-mono text-fg">r{r.number}</span>
      {r.message && <span className="text-sec"> {r.message}</span>}
      {r.source === "rollback" && <span className="text-sec"> rollback</span>}
    </span>
  );
}

const SHOWN = 5;

/**
 * The latest releases, each one's after against its before: changes
 * past chance in colour, the rest quiet. The newest five until asked
 * for all.
 */
export function ReleasesTable({
  project,
  site,
}: {
  project: string;
  site: Site;
}) {
  const { data } = useQuery(siteReleasesQuery(project, site.name));
  const [all, setAll] = useState(false);
  const releases = data?.releases ?? [];
  if (!data || !releases.length) return null;
  const shown = all ? releases : releases.slice(0, SHOWN);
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
      <div className="overflow-x-auto" data-wide>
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
            {shown.map((r) => (
              <Row key={r.number} r={r} data={data} />
            ))}
          </tbody>
        </table>
      </div>
      {releases.length > SHOWN && (
        <Button small className="self-start" onClick={() => setAll(!all)}>
          {all ? "Show fewer" : `Show all ${releases.length}`}
        </Button>
      )}
    </section>
  );
}

function Row({ r, data }: { r: SiteRelease; data: SiteReleases }) {
  const { before: b, after: a } = r;
  const known = data.store_online && r.verdict !== "early";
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
