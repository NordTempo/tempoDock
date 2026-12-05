import { useQuery } from "@tanstack/react-query";
import { ErrorBlock } from "../../ui/ErrorBlock";
import { Panel } from "../../ui/kit";
import { type Filter, type StatsRange, siteRetentionQuery } from "./data";
import { count } from "./parts";
import { NeedsRemember } from "./UsersView";

// A site's retention (ADR 0122): the people first seen in each day or
// week of the range, and the share of them seen again in each one after,
// bluer the more came back. Needs Remember visitors.

/** The most periods a cohort table shows (the API's cap). */
const maxPeriods = 16;
const day = 86_400_000;

export function RetentionView({
  project,
  site,
  range,
  filters,
  bucket,
  onBucket,
}: {
  project: string;
  site: string;
  range: StatsRange;
  filters: Filter[];
  /** Days or weeks; the API picks by the range when not given. */
  bucket?: "day" | "week";
  onBucket: (b: "day" | "week") => void;
}) {
  const { data, error, refetch } = useQuery(
    siteRetentionQuery(project, site, range, filters, bucket),
  );
  if (error) return <ErrorBlock error={error} onRetry={() => refetch()} />;
  if (!data) return <p className="text-mut">Loading…</p>;
  if (!data.remembers)
    return (
      <NeedsRemember project={project} site={site}>
        Visitors are a new hash every day, so nobody comes back.
      </NeedsRemember>
    );
  if (!data.store_online)
    return <p className="text-warn-text">{data.store_error}</p>;
  const cohorts = data.cohorts ?? [];
  const periods = Math.max(1, ...cohorts.map((c) => (c.active ?? []).length));
  const word = data.bucket === "week" ? "Week" : "Day";
  const fitsDays = (data.to - data.from) / day <= maxPeriods;
  return (
    <div className="flex flex-col gap-3">
      {data.notice && <p className="text-xs text-mut">{data.notice}</p>}
      <div className="flex items-center gap-3">
        <h2 className="font-semibold">Who comes back</h2>
        <span className="seg ml-auto">
          {(["day", "week"] as const).map((b) => (
            <button
              key={b}
              type="button"
              aria-pressed={data.bucket === b}
              disabled={b === "day" && !fitsDays}
              title={
                b === "day" && !fitsDays
                  ? `Days need a range of ${maxPeriods} days or less`
                  : undefined
              }
              onClick={() => onBucket(b)}
            >
              {b === "day" ? "Days" : "Weeks"}
            </button>
          ))}
        </span>
      </div>
      <Panel className="overflow-x-auto">
        <table className="tabular-nums">
          <thead>
            <tr>
              <th className="w-24">{word} of</th>
              <th className="w-16 text-right">New</th>
              {Array.from({ length: periods }, (_, i) => (
                // biome-ignore lint/suspicious/noArrayIndexKey: periods are positions
                <th key={i} className="text-center">
                  {i === 0 ? word : `+${i}`}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {cohorts.map((c) => (
              <tr key={c.start}>
                <td className="text-sec">
                  {new Date(c.start).toLocaleDateString("en-GB", {
                    day: "numeric",
                    month: "short",
                    timeZone: "UTC",
                  })}
                </td>
                <td className="text-right text-mut">{count(c.size)}</td>
                {Array.from({ length: periods }, (_, i) => {
                  const n = c.active?.[i];
                  if (n === undefined)
                    // biome-ignore lint/suspicious/noArrayIndexKey: periods are positions
                    return <td key={i} />;
                  const pct = c.size ? Math.round((n / c.size) * 100) : 0;
                  return (
                    <td
                      // biome-ignore lint/suspicious/noArrayIndexKey: periods are positions
                      key={i}
                      title={`${count(n)} of ${count(c.size)}`}
                      className="text-center"
                      style={{
                        background: `color-mix(in srgb, var(--color-info) ${Math.round(8 + pct * 0.47)}%, transparent)`,
                      }}
                    >
                      {pct}%
                    </td>
                  );
                })}
              </tr>
            ))}
            {cohorts.length === 0 && (
              <tr>
                <td colSpan={periods + 2} className="text-mut">
                  Nobody new in this range yet.
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </Panel>
      <p className="text-xs text-mut">
        Share of each {word.toLowerCase()}'s new visitors seen again later.
        People count from when Remember visitors was turned on.
      </p>
    </div>
  );
}
