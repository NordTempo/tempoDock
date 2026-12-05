import { useQuery } from "@tanstack/react-query";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { Panel } from "../../ui/kit";
import { type Filter, type StatsRange, sitePagesQuery } from "./data";
import { count, duration, filled, Spark } from "./parts";

// A site's pages (ADR 0121): each page's visitors over the range, views,
// time to the next page, bounce and exit rates, and LCP, the most visited
// first.

/** LCP's limits: good up to 2.5 s, poor past 4 s (Web Vitals). */
const lcpGood = 2500;
const lcpPoor = 4000;

export function PagesView({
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
  const { data, error, refetch } = useQuery(
    sitePagesQuery(project, site, range, filters),
  );
  if (error) return <ErrorBlock error={error} onRetry={() => refetch()} />;
  if (!data) return <p className="text-mut">Loading…</p>;
  if (!data.store_online)
    return <p className="text-warn-text">{data.store_error}</p>;
  const pages = data.pages ?? [];
  const bucket = data.bucket;
  return (
    <div className="flex flex-col gap-3">
      {data.notice && <p className="text-xs text-mut">{data.notice}</p>}
      <Panel className="overflow-x-auto">
        <table className="tabular-nums">
          <thead>
            <tr>
              <th>Page</th>
              <th className="w-36 max-sm:hidden">Visitors over time</th>
              <th className="w-20 text-right">Visitors</th>
              <th className="w-20 text-right max-sm:hidden">Views</th>
              <th
                className="w-24 text-right"
                title="Mean time to the next page in the session"
              >
                Time on page
              </th>
              <th
                className="w-16 text-right"
                title="Sessions that began here and saw no other page"
              >
                Bounce
              </th>
              <th
                className="w-16 text-right max-sm:hidden"
                title="Views that ended their session"
              >
                Exit
              </th>
              <th
                className="w-20 text-right max-sm:hidden"
                title="75th percentile of the largest contentful paint"
              >
                LCP
              </th>
            </tr>
          </thead>
          <tbody>
            {pages.map((p) => (
              <tr key={p.path}>
                <td className="max-w-0 truncate font-mono" title={p.path}>
                  {p.path}
                </td>
                <td className="max-sm:hidden">
                  <Spark
                    values={filled(p.series ?? [], data.from, data.to, bucket)}
                    className="block h-5 w-32"
                  />
                </td>
                <td className="text-right">{count(p.visitors)}</td>
                <td className="text-right max-sm:hidden">{count(p.views)}</td>
                <td className="text-right">
                  {p.views > p.exits ? duration(p.time_on_page_ms) : "-"}
                </td>
                <td className="text-right">{rate(p.bounces, p.entries)}</td>
                <td className="text-right max-sm:hidden">
                  {rate(p.exits, p.views)}
                </td>
                <td
                  className={`text-right max-sm:hidden ${!p.lcp_ms ? "text-mut" : p.lcp_ms <= lcpGood ? "text-ok" : p.lcp_ms > lcpPoor ? "text-fail" : "text-warn"}`}
                >
                  {p.lcp_ms ? `${(p.lcp_ms / 1000).toFixed(1)}s` : "-"}
                </td>
              </tr>
            ))}
            {pages.length === 0 && (
              <tr>
                <td colSpan={8} className="text-mut">
                  No page views in this range.
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </Panel>
    </div>
  );
}

/** n of all as a whole percentage, "-" when all is 0. */
const rate = (n: number, all: number) =>
  all ? `${Math.round((n / all) * 100)}%` : "-";
