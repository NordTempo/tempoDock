import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useEventListener } from "../../ui/hooks";
import { Button, Menu } from "../../ui/kit";
import {
  type CompareTo,
  type PickedRange,
  type Site,
  type StatsRange,
  siteCalendarQuery,
} from "./data";
import { bounds, custom, dayAfter, dayStart, length, nextDay } from "./ranges";

// The site's date picker (Saile's pick: A): ‹ the range › in the bar, the
// arrows stepping by its length. It opens on named ranges with their
// keys, ranges from the service's releases and its latest outage, two
// months with release and outage dots to pick days on, and what the
// numbers are compared with.

const DAY = 86_400_000;

/** The picker's named ranges, their labels and keys. */
const presets: [PickedRange, string, string?][] = [
  ["today", "Today", "T"],
  ["yesterday", "Yesterday", "Y"],
  ["24h", "Last 24 hours"],
  ["7d", "Last 7 days", "W"],
  ["30d", "Last 30 days", "M"],
  ["90d", "Last 90 days"],
  ["month", "This month"],
  ["lastmonth", "Last month"],
  ["year", "This year"],
  ["all", "All time", "A"],
];
const names = new Map<string, string>([
  ...presets.map(([r, l]): [string, string] => [r, l]),
  ["12m", "Last 12 months"],
]);
const keyed = new Map(
  presets.flatMap(([r, , k]) => (k ? [[k.toLowerCase(), r] as const] : [])),
);

/** "Nov 3", or "Nov 3, 2025" outside this year. */
function date(t: number) {
  const d = new Date(t);
  return d.toLocaleDateString("en", {
    month: "short",
    day: "numeric",
    ...(d.getFullYear() !== new Date().getFullYear() && { year: "numeric" }),
  });
}

/** "Nov 3 – Nov 9": first and last day; one day alone. */
const days = (from: number, last: number) =>
  dayStart(from) === dayStart(last)
    ? date(from)
    : `${date(from)} – ${date(last)}`;

/** The bar's words for a range: its name, or its days. */
function label(value: PickedRange, resolved: StatsRange) {
  const name = names.get(value);
  if (name) return name;
  const [from, to] = bounds(resolved);
  return resolved.endsWith("..") ? `Since ${date(from)}` : days(from, to - 1);
}

const compared = (resolved: StatsRange, cmp?: CompareTo) =>
  cmp === "none"
    ? ""
    : cmp === "year"
      ? "vs a year before"
      : `vs previous ${length(resolved)}`;

/** Whether a key press is someone typing rather than a shortcut. */
const typing = (e: KeyboardEvent) =>
  e.ctrlKey ||
  e.metaKey ||
  e.altKey ||
  (e.target instanceof HTMLElement &&
    (e.target.isContentEditable ||
      ["INPUT", "TEXTAREA", "SELECT"].includes(e.target.tagName)));

export function DatePicker({
  project,
  site,
  value,
  resolved,
  cmp,
  onChange,
}: {
  project: string;
  site: Site;
  /** The range as the URL keeps it. */
  value: PickedRange;
  /** The range it queries. */
  resolved: StatsRange;
  cmp?: CompareTo;
  onChange: (change: { range?: PickedRange; cmp?: CompareTo | null }) => void;
}) {
  useEventListener(document, "keydown", (e) => {
    const r = keyed.get(e.key.toLowerCase());
    if (r && !typing(e)) onChange({ range: r });
  });
  const [from, to] = bounds(resolved);
  const now = Date.now();
  const len = to - from;
  // A step that reaches now runs until now again.
  const step = (dir: -1 | 1) => {
    const f = from + dir * len;
    const t = to + dir * len;
    onChange({ range: t >= now - 60_000 ? custom(f) : custom(f, t) });
  };
  const sub = compared(resolved, cmp);
  const shown = label(value, resolved);
  return (
    <span className="inline-flex items-stretch rounded-ctl border border-edge">
      <button
        type="button"
        aria-label="Previous range"
        className="w-7 text-mut hover:bg-hover hover:text-fg"
        onClick={() => step(-1)}
      >
        ‹
      </button>
      <Menu
        label={`Date range: ${shown}${sub ? ` ${sub}` : ""}`}
        dialog
        right
        className="border-x border-edge"
        popupClassName="p-0"
        button={
          <span className="flex items-baseline gap-2 px-2.5 py-1 text-sm hover:bg-hover">
            <span className="text-fg">{shown}</span>
            {sub && <span className="text-xs text-mut">{sub}</span>}
          </span>
        }
      >
        {(close) => (
          <Panel
            project={project}
            site={site}
            value={value}
            from={from}
            to={to}
            cmp={cmp}
            onPick={(change) => {
              onChange(change);
              close();
            }}
          />
        )}
      </Menu>
      <button
        type="button"
        aria-label="Next range"
        disabled={to >= now - 60_000}
        className="w-7 text-mut hover:bg-hover hover:text-fg disabled:text-dash disabled:hover:bg-transparent"
        onClick={() => step(1)}
      >
        ›
      </button>
    </span>
  );
}

/** The first of t's month, moved by n months. */
const month = (t: number, n = 0) => {
  const d = new Date(t);
  return new Date(d.getFullYear(), d.getMonth() + n, 1).getTime();
};

/** The picker's panel: named and release ranges, two months, compare. */
function Panel({
  project,
  site,
  value,
  from,
  to,
  cmp,
  onPick,
}: {
  project: string;
  site: Site;
  value: PickedRange;
  from: number;
  to: number;
  cmp?: CompareTo;
  onPick: (change: { range: PickedRange; cmp: CompareTo | null }) => void;
}) {
  // Days picked so far, first and last; last null until the second click.
  const [pick, setPick] = useState<{ first: number; last: number | null }>({
    first: dayStart(from),
    last: dayStart(to - 1),
  });
  // The right of the two months shown.
  const [shown, setShown] = useState(() => month(to - 1));
  const [compare, setCompare] = useState<CompareTo | null>(cmp ?? null);
  const cal = useQuery(
    siteCalendarQuery(project, site.name, month(shown, -1), month(shown, 1)),
  ).data;
  const pickRange = (range: PickedRange) => onPick({ range, cmp: compare });
  const [newest, before] = cal?.latest ?? [];
  const outage = cal?.outages?.at(-1);
  const releases: [string, PickedRange][] = [];
  if (newest)
    releases.push([`Since r${newest.number}`, custom(Date.parse(newest.at))]);
  if (before) {
    releases.push([`Since r${before.number}`, custom(Date.parse(before.at))]);
    if (newest)
      releases.push([
        `r${before.number} until r${newest.number}`,
        custom(Date.parse(before.at), Date.parse(newest.at)),
      ]);
  }
  if (outage) {
    const t = Date.parse(outage.from);
    releases.push([
      `Around the outage, ${date(t)}`,
      custom(dayAfter(t, -1), dayAfter(t, 2)),
    ]);
  }
  const last = pick.last ?? pick.first;
  // Days not touched keep the range as it is: a comparison changed alone
  // leaves "Last 24 hours" running until now.
  const [touched, setTouched] = useState(false);
  const apply = () => {
    if (!touched) return pickRange(value);
    const end = nextDay(last);
    pickRange(end > Date.now() ? custom(pick.first) : custom(pick.first, end));
  };
  const onDay = (t: number) => {
    setTouched(true);
    setPick(
      pick.last !== null
        ? { first: t, last: null }
        : t < pick.first
          ? { first: t, last: pick.first }
          : { first: pick.first, last: t },
    );
  };
  const marks = { releases: cal?.releases ?? [], outages: cal?.outages ?? [] };
  return (
    <div className="grid text-sm sm:grid-cols-[180px_auto]">
      <div className="flex max-h-[440px] flex-col gap-px overflow-y-auto border-b border-line p-1.5 sm:border-r sm:border-b-0">
        {presets.map(([r, name, key]) => (
          <button
            key={r}
            type="button"
            aria-pressed={value === r}
            onClick={() => pickRange(r)}
            className="flex justify-between gap-2 rounded-tag px-2 py-1 text-left text-sec hover:bg-hover aria-pressed:bg-sel aria-pressed:text-fg"
          >
            {name}
            {key && <kbd className="font-mono text-2xs text-mut">{key}</kbd>}
          </button>
        ))}
        {releases.length > 0 && (
          <>
            <span className="px-2 pt-2 pb-0.5 text-xs text-mut">Releases</span>
            {releases.map(([name, r]) => (
              <button
                key={name}
                type="button"
                onClick={() => pickRange(r)}
                className="rounded-tag px-2 py-1 text-left text-sec hover:bg-hover"
              >
                {name}
              </button>
            ))}
          </>
        )}
      </div>
      <div className="flex flex-col">
        <div className="flex flex-wrap gap-5 px-3 pt-3">
          {[month(shown, -1), shown].map((m, i) => (
            <Month
              key={m}
              start={m}
              pick={pick}
              marks={marks}
              onDay={onDay}
              onMove={(n) => setShown(month(shown, n))}
              arrow={i === 0 ? -1 : 1}
            />
          ))}
        </div>
        <div className="mt-auto flex flex-wrap items-center gap-x-3 gap-y-2 border-t border-line px-3 py-2">
          <fieldset className="seg" aria-label="Compare with">
            {(
              [
                [null, "Previous period"],
                ["year", "A year before"],
                ["none", "No comparison"],
              ] as const
            ).map(([c, name]) => (
              <button
                key={name}
                type="button"
                aria-pressed={compare === c}
                onClick={() => setCompare(c)}
              >
                {name}
              </button>
            ))}
          </fieldset>
          <span className="flex gap-3 text-xs text-mut">
            <span className="flex items-center gap-1">
              <i className="size-1.5 rounded-full bg-info" />
              release
            </span>
            <span className="flex items-center gap-1">
              <i className="size-1.5 rounded-full bg-fail" />
              outage
            </span>
          </span>
          <span className="flex-1" />
          <span className="text-xs text-mut tabular-nums">
            {pick.last === null
              ? "Pick the last day"
              : `${days(pick.first, last)} · ${Math.round((nextDay(last) - pick.first) / DAY)} days`}
          </span>
          <Button small primary onClick={apply}>
            Apply
          </Button>
        </div>
      </div>
    </div>
  );
}

/** A month's days, Monday first, with release and outage dots. */
function Month({
  start,
  pick,
  marks,
  onDay,
  onMove,
  arrow,
}: {
  start: number;
  pick: { first: number; last: number | null };
  marks: {
    releases: { number: number; at: string }[];
    outages: { from: string }[];
  };
  onDay: (t: number) => void;
  onMove: (n: number) => void;
  /** Which side's arrow this month has. */
  arrow: -1 | 1;
}) {
  const first = new Date(start);
  const offset = (first.getDay() + 6) % 7;
  const count = new Date(
    first.getFullYear(),
    first.getMonth() + 1,
    0,
  ).getDate();
  const today = dayStart(Date.now());
  const hi = pick.last ?? pick.first;
  const title = first.toLocaleDateString("en", {
    month: "long",
    year: "numeric",
  });
  const nav = (
    <button
      type="button"
      aria-label={arrow < 0 ? "Earlier months" : "Later months"}
      onClick={() => onMove(arrow)}
      className="w-6 rounded-tag text-mut hover:bg-hover hover:text-fg"
    >
      {arrow < 0 ? "‹" : "›"}
    </button>
  );
  return (
    <div className="w-[224px]">
      <div className="mb-1 flex items-center justify-between text-sm text-fg">
        {arrow < 0 ? nav : <span className="w-6" />}
        {title}
        {arrow > 0 ? nav : <span className="w-6" />}
      </div>
      <div className="grid grid-cols-7 text-center text-xs tabular-nums">
        {["Mo", "Tu", "We", "Th", "Fr", "Sa", "Su"].map((d) => (
          <span key={d} className="py-1 text-mut">
            {d}
          </span>
        ))}
        {Array.from({ length: offset }, (_, i) => (
          <span key={i} />
        ))}
        {Array.from({ length: count }, (_, i) => {
          const t = new Date(
            first.getFullYear(),
            first.getMonth(),
            i + 1,
          ).getTime();
          const next = nextDay(t);
          const released = marks.releases.filter((r) => {
            const at = Date.parse(r.at);
            return at >= t && at < next;
          });
          const down = marks.outages.some((o) => {
            const at = Date.parse(o.from);
            return at >= t && at < next;
          });
          const end = t === pick.first || t === hi;
          const inside = t > pick.first && t < hi;
          const tip = [
            released.length > 0 &&
              `r${released.map((r) => r.number).join(", r")} went live`,
            down && "down",
          ]
            .filter(Boolean)
            .join(" · ");
          return (
            <button
              key={t}
              type="button"
              disabled={t > today}
              title={tip || undefined}
              onClick={() => onDay(t)}
              className={`relative h-7 rounded-tag ${end ? "bg-fg font-medium text-page" : inside ? "bg-sel text-fg" : "text-sec hover:bg-hover"} ${t === today && !end ? "underline underline-offset-2" : ""} disabled:text-dash disabled:hover:bg-transparent`}
            >
              {i + 1}
              {(released.length > 0 || down) && (
                <span className="absolute inset-x-0 bottom-0.5 flex justify-center gap-0.5">
                  {released.length > 0 && (
                    <i className="size-1 rounded-full bg-info" />
                  )}
                  {down && <i className="size-1 rounded-full bg-fail" />}
                </span>
              )}
            </button>
          );
        })}
      </div>
    </div>
  );
}
