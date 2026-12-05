import type { SiteMarker } from "./data";

// Pieces the analytics views share: number formats, a value's label,
// changes against the period before, the KPI row's cells and the chart's
// markers.

export const count = (n: number) => n.toLocaleString("en-US");

/**
 * A count chart's values: whole, or with one decimal below 10, so 7
 * visitors over 30 days average 0.2 a day rather than 0.
 */
export const charted = (v: number) => {
  const r = Math.round(v * 10) / 10;
  return r < 10 && !Number.isInteger(r) ? r.toFixed(1) : count(Math.round(r));
};

const regions = new Intl.DisplayNames(["en"], { type: "region" });
/** A country's name from its ISO code ("NO": Norway). */
export const country = (code: string) => {
  try {
    return regions.of(code) ?? code;
  } catch {
    return code;
  }
};

/** How a dimension's value reads; services and releases come labelled. */
export const shown = (
  dimension: string,
  row: { value: string; label?: string },
) =>
  row.label ||
  (row.value === ""
    ? dimension === "referrer" || dimension === "channel"
      ? "Direct"
      : "(none)"
    : dimension === "country"
      ? country(row.value)
      : row.value);

/**
 * A KPI's change: its short words ("+12%"), the full sentence for its
 * title ("+12% vs previous 24h"), whether it is good, and whether it is
 * small. The tiles say once which period they compare with.
 */
export type Change = {
  text: string;
  long: string;
  up: boolean;
  quiet?: boolean;
};

/**
 * A change against the previous period, naming it: "+12% vs previous
 * 24h". Nothing without a previous period (a bare "new" read as new
 * visitors), and the difference itself ("+888 vs previous 24h", through
 * `fmt`) past +999%, since a percentage of next to nothing says little.
 * Those, and changes under 10%, are quiet.
 */
export function delta(
  now: number,
  before: number,
  against = "previous period",
  fmt: (n: number) => string = count,
): Change | undefined {
  if (!before) return undefined;
  const vs = ` vs ${against}`;
  const pct = Math.round(((now - before) / before) * 100);
  if (pct > 999) {
    const text = `+${fmt(now - before)}`;
    return { text, long: text + vs, up: true, quiet: true };
  }
  const text = `${pct >= 0 ? "+" : "−"}${Math.abs(pct)}%`;
  return { text, long: text + vs, up: pct >= 0, quiet: Math.abs(pct) < 10 };
}

/** A rate's change in percentage points; a lower bounce rate is good. */
export function points(
  now: number,
  before: number,
  against = "previous period",
): Change {
  const pts = Math.round((now - before) * 100);
  const text = `${pts > 0 ? "+" : pts < 0 ? "−" : "±"}${Math.abs(pts)} pts`;
  return {
    text,
    long: `${text} vs ${against}`,
    up: pts <= 0,
    quiet: Math.abs(pts) < 2,
  };
}

/** 2m 48s. */
export function duration(ms: number) {
  const s = Math.round(ms / 1000);
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${s % 60}s`;
}

export function Kpi({
  label,
  value,
  change,
  on,
  onClick,
  note,
}: {
  label: string;
  value: string;
  change?: Change;
  /** A quiet line under the change, with its explanation on hover. */
  note?: { text: string; title: string };
  /** The metric the chart shows; set only for those it can show. */
  on?: boolean;
  onClick?: () => void;
}) {
  // The change on its own line, never wrapped; none without a previous period.
  const content = (
    <>
      <span className={`block truncate text-xs ${on ? "text-fg" : "text-mut"}`}>
        {label}
      </span>
      <span className="block truncate text-lg font-semibold">{value}</span>
      {change && (
        <span
          className={`block truncate text-xs ${change.quiet ? "text-mut" : change.up ? "text-ok" : "text-fail"}`}
          title={change.long}
        >
          {change.text}
        </span>
      )}
      {note && (
        <span className="block truncate text-xs text-mut" title={note.title}>
          {note.text}
        </span>
      )}
    </>
  );
  return onClick ? (
    <button
      type="button"
      aria-pressed={on}
      onClick={onClick}
      className={`min-w-0 border-b-2 pb-1 text-left ${on ? "border-fg" : "border-transparent"}`}
    >
      {content}
    </button>
  ) : (
    <div className="min-w-0 border-b-2 border-transparent pb-1">{content}</div>
  );
}

/** A site's markers as its charts draw them: "deploy: web r44", "r44" at the line's top. */
export const chartMarkers = (
  markers: readonly SiteMarker[] | null | undefined,
) =>
  (markers ?? []).map((m) => ({
    t: Date.parse(m.at),
    label: `${m.kind}: ${m.message}`,
    short: m.kind === "deploy" ? m.message.split(" ").at(-1) : m.kind,
  }));

/**
 * Values as a line over a faint area, scaled to the largest and
 * stretched to its box. Nothing under two values.
 */
export function Spark({
  values,
  className,
}: {
  values: readonly number[];
  className: string;
}) {
  if (values.length < 2) return <span className={className} />;
  const max = Math.max(1, ...values);
  const w = values.length - 1;
  const line = values
    .map((v, i) => `${i ? "L" : "M"}${i} ${(1 - v / max) * 29 + 1}`)
    .join("");
  return (
    <svg
      viewBox={`0 0 ${w} 30`}
      preserveAspectRatio="none"
      aria-hidden
      className={`text-info ${className}`}
    >
      <path d={`${line}L${w} 30L0 30Z`} fill="currentColor" opacity={0.12} />
      <path
        d={line}
        fill="none"
        stroke="currentColor"
        strokeWidth={1.25}
        strokeLinejoin="round"
        vectorEffect="non-scaling-stroke"
      />
    </svg>
  );
}

const bucketMs = { hour: 3_600_000, day: 86_400_000 } as const;

/**
 * A sparse series (only the buckets with counts) as one value per
 * bucket from..to, zeros where it has none.
 */
export function filled(
  series: readonly { t: number; count: number }[],
  from: number,
  to: number,
  bucket: keyof typeof bucketMs,
): number[] {
  const w = bucketMs[bucket];
  const at = new Map(series.map((p) => [p.t, p.count]));
  const out: number[] = [];
  for (let t = from - (from % w); t < to; t += w) out.push(at.get(t) ?? 0);
  return out;
}
