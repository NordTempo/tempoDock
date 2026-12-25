import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { useOrg } from "../../shell/location";
import { ago } from "../../ui/format";
import { useMountEffect } from "../../ui/hooks";
import { Icon } from "../../ui/icons";
import { Button } from "../../ui/kit";
import { DoneMenu } from "./DoneMenu";
import {
  type ErrorFilter,
  type ErrorIssue,
  errorChangesQuery,
  errorsQuery,
  useMarkErrorsSeen,
} from "./data";
import {
  isNow,
  isOpen,
  lastDay,
  reason,
  spikeText,
  titleOf,
  tone,
} from "./parts";

/**
 * The org's open errors (the route loads them). A list that fails throws
 * to the route's error page.
 */
export const useOpenErrors = (filter: ErrorFilter) =>
  useQuery({
    ...errorsQuery({ ...filter, since: "seen" }),
    placeholderData: keepPreviousData,
    throwOnError: true,
  });

const none: ReadonlySet<number> = new Set();

/**
 * The org's errors in two halves (ADR 2026-12-25-errors-now-and-stopped):
 * what is happening now, with everyday errors folded into one line, and
 * what stopped, the older ones folded. Fixed and hidden ones fold at the
 * foot. Errors that are new, back or spiking since you last looked are
 * bold for as long as you stay; looking marks them seen, once the filter
 * leaves none of them out.
 */
export function OrgErrors({
  errors,
  filter,
  onFilter,
}: {
  errors: ReturnType<typeof useOpenErrors>;
  filter: ErrorFilter;
  onFilter: (next: ErrorFilter) => void;
}) {
  const [bold, setBold] = useState(none);
  const [seen, setSeen] = useState(false);
  const all = useQuery({ ...errorChangesQuery, refetchOnMount: "always" });
  const closed = useQuery({
    ...errorsQuery({ ...filter, state: "resolved" }),
    placeholderData: keepPreviousData,
  }).data;
  const issues = errors.data?.issues ?? [];
  const changed = issues.filter((i) => i.changed);
  if (changed.some((i) => !bold.has(i.id)))
    setBold(new Set([...bold, ...changed.map((i) => i.id)]));
  const picked = !!(filter.project || filter.environment || filter.service);
  const elsewhere =
    errors.isFetching || (picked && (all.isFetching || !all.data))
      ? undefined
      : picked && all.data
        ? Math.max(0, all.data.changes - changed.length)
        : 0;
  if (elsewhere === 0 && !seen) setSeen(true);

  const open = [...issues].sort(byAttention);
  const now = open.filter(isNow);
  const stopped = open.filter((i) => !isNow(i));
  const look = (i: ErrorIssue) => reason(i) !== "";
  const usual = now.filter((i) => !look(i));
  const older = stopped.filter((i) => !look(i));
  const day = usual.reduce((n, i) => n + lastDay(i), 0);
  const gone = closed?.issues ?? [];
  const rows = (xs: ErrorIssue[]) => (
    <ul>
      {xs.map((i) => (
        <Row key={i.id} issue={i} unseen={bold.has(i.id)} />
      ))}
    </ul>
  );
  return (
    <div
      className={`@container flex min-w-0 flex-col gap-6 ${errors.isPlaceholderData ? "opacity-60" : ""}`}
      aria-busy={errors.isPlaceholderData}
    >
      {seen && <MarkSeen />}
      {!!elsewhere && !seen && (
        <Button
          small
          className="self-start"
          onClick={() =>
            onFilter({
              project: undefined,
              environment: undefined,
              service: undefined,
            })
          }
        >
          {elsewhere} new elsewhere
        </Button>
      )}
      {open.length === 0 ? (
        <p>No errors. New ones show here as they happen.</p>
      ) : (
        <section>
          <h2 className="pb-2 font-semibold">
            {now.length ? "Happening now" : "Nothing is happening now"}
          </h2>
          {now.length > 0 && <Head />}
          {rows(now.filter(look))}
          <Fold
            label={`${usual.length} ${usual.length < now.length ? "more " : ""}as usual, ${day.toLocaleString("en-US")} in 24 h`}
            n={usual.length}
          >
            {rows(usual)}
          </Fold>
        </section>
      )}
      {stopped.length > 0 && (
        <section>
          <h2 className="pb-2 font-semibold">Stopped</h2>
          {now.length ? <div className="border-t border-line" /> : <Head />}
          {rows(stopped.filter(look))}
          <Fold label={`${older.length} older`} n={older.length}>
            {rows(older)}
          </Fold>
        </section>
      )}
      <Fold
        label={`Fixed and hidden · ${gone.length}${closed?.truncated ? "+" : ""}`}
        n={gone.length}
      >
        {rows(gone)}
      </Fold>
      {errors.data?.truncated && (
        <p className="text-xs">
          The newest errors only. Pick a project or service to see the rest.
        </p>
      )}
    </div>
  );
}

function MarkSeen() {
  const markSeen = useMarkErrorsSeen();
  useMountEffect(() => markSeen.mutate());
  return null;
}

const order = { spiking: 0, back: 1, new: 2, "": 3 };

/** Spiking, back and new first, then the busiest, then the latest. */
const byAttention = (a: ErrorIssue, b: ErrorIssue) =>
  order[reason(a)] - order[reason(b)] ||
  lastDay(b) - lastDay(a) ||
  Date.parse(b.last_seen) - Date.parse(a.last_seen);

function Fold({
  label,
  n,
  children,
}: {
  label: string;
  /** How many rows it holds; none, no fold. */
  n: number;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  if (n === 0) return null;
  return (
    <div>
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className="flex w-full items-center gap-2 border-b border-soft py-2.5 text-left text-sm hover:bg-hover"
      >
        <Icon name={open ? "chevronDown" : "chevronRight"} size={12} />
        {label}
      </button>
      {open && children}
    </div>
  );
}

const grid =
  "@min-[760px]:grid-cols-[56px_minmax(0,1fr)_minmax(0,168px)_64px_56px_64px_minmax(72px,auto)]";

function Head() {
  return (
    <div
      aria-hidden
      className={`grid ${grid} gap-x-3.5 border-b border-line pb-1.5 text-xs text-sec @max-[760px]:hidden`}
    >
      <span />
      <span>Error</span>
      <span>Service</span>
      <span>Seen in</span>
      <span className="text-right">24 h</span>
      <span className="text-right">Last</span>
      <span />
    </div>
  );
}

const source: Record<ErrorIssue["source"], string> = {
  frontend: "browser",
  traffic: "requests",
  logs: "logs",
};

function Row({ issue: i, unseen }: { issue: ErrorIssue; unseen: boolean }) {
  const org = useOrg();
  const word = isOpen(i)
    ? i.spike && !isNow(i)
      ? "spiked"
      : reason(i)
    : i.state === "ignored"
      ? "hidden"
      : i.ignored_at
        ? "quiet"
        : "fixed";
  const n = lastDay(i).toLocaleString("en-US");
  const title = titleOf(i);
  const wide = "@max-[760px]:hidden";
  const where = (
    <>
      {i.project}/{i.service}
      {i.environment !== "production" && (
        <span className="font-sans text-faint"> {i.environment}</span>
      )}
    </>
  );
  return (
    <li
      className={`grid grid-cols-[minmax(0,1fr)_auto] ${grid} items-center gap-x-3.5 border-b border-soft py-1.5`}
    >
      <span className={`text-xs ${tone(i) || "text-sec"} ${wide}`}>{word}</span>
      <div className="min-w-0">
        <span className="block truncate text-xs text-sec @min-[760px]:hidden">
          {word && <span className={tone(i)}>{word} </span>}
          <span className="font-mono">{where}</span>
        </span>
        <Link
          to="/$org/errors/$id"
          params={{ org, id: String(i.id) }}
          className={`block min-h-[24px] text-fg no-underline hover:underline ${unseen ? "font-semibold" : ""}`}
          title={title}
        >
          <span className="line-clamp-2 wrap-anywhere @min-[760px]:line-clamp-1">
            {title}
          </span>
          {unseen && <span className="sr-only"> (new to you)</span>}
        </Link>
        {i.spike && (
          <span className="block text-xs text-sec">{spikeText(i)}</span>
        )}
        <span className="block text-xs text-sec @min-[760px]:hidden">
          {n} in 24 h · {ago(i.last_seen)}
        </span>
      </div>
      <span className={`truncate font-mono text-xs text-sec ${wide}`}>
        {where}
      </span>
      <span className={`text-xs text-sec ${wide}`}>{source[i.source]}</span>
      <span className={`text-right tabular-nums ${wide}`}>{n}</span>
      <span className={`text-right text-xs text-sec ${wide}`}>
        {ago(i.last_seen)}
      </span>
      <span className="flex justify-end @max-[760px]:has-[form]:col-span-full">
        {isOpen(i) && <DoneMenu issue={i} small />}
      </span>
    </li>
  );
}
