import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { remembered } from "../../data/remembered";
import { useOrg } from "../../shell/location";
import { ago, clock, plural } from "../../ui/format";
import { useMountEffect } from "../../ui/hooks";
import { Icon } from "../../ui/icons";
import { Button, ErrorText } from "../../ui/kit";
import {
  type ErrorFilter,
  type ErrorIssue,
  type ErrorRelease,
  errorsQuery,
  useErrorChanges,
  useMarkErrorsSeen,
  useResolveError,
} from "./data";
import { IssueTable, ListFoot, Spark } from "./ErrorsView";
import { IgnoreMenu } from "./IgnoreMenu";
import { lastDay, spikeText } from "./parts";

const day = 86_400_000;

/**
 * The org's errors since you last looked, for one visit: the list asked
 * with since=seen (the route loads it), then held to the time that
 * returned, so marking seen (once nothing that changed is left out by
 * the filter) doesn't empty the page while you read it. Earlier widens
 * the window a day at a time. Undefined until the list is in; a list that fails
 * throws to the route's error page.
 */
export function useChanges(filter: ErrorFilter) {
  const all = useErrorChanges();
  const [held, setHeld] = useState<{
    since: string;
    first: string;
    seenAt?: string;
    ids: Set<number>;
    /** The changes the nav's count no longer has: marked seen in this visit. */
    seen: Set<number>;
  }>();
  const query = useQuery({
    ...errorsQuery({ ...filter, since: held?.since ?? "seen" }),
    placeholderData: keepPreviousData,
    throwOnError: true,
  });
  const list = query.data;
  if (!held && list?.since) {
    const ids = (list.issues ?? []).filter((i) => i.changed).map((i) => i.id);
    setHeld({
      since: list.since,
      first: list.since,
      seenAt: list.seen_at,
      ids: new Set(ids),
      seen: new Set(),
    });
  }
  if (held && all === 0 && !query.isPlaceholderData) {
    const unseen = list?.issues?.filter(
      (i) => i.changed && !held.seen.has(i.id),
    );
    if (unseen?.length)
      setHeld({
        ...held,
        seen: new Set([...held.seen, ...unseen.map((i) => i.id)]),
      });
  }
  if (!list) return undefined;
  const picked = !!(filter.project || filter.environment || filter.service);
  const narrow =
    query.isPlaceholderData || held?.since !== held?.first
      ? undefined
      : list.issues?.filter((i) => i.changed && !held?.seen.has(i.id)).length;
  const since = held?.since ?? list.since ?? "";
  const seenAt = held?.seenAt ?? list.seen_at;
  return {
    list,
    loading: query.isPlaceholderData,
    /** How many changes the filter leaves out; undefined while unknown. */
    elsewhere: !picked
      ? 0
      : all === undefined || narrow === undefined
        ? undefined
        : Math.max(0, all - narrow),
    since:
      since !== (held?.first ?? since)
        ? `since ${when(Date.parse(since))}`
        : seenAt
          ? `since you looked ${ago(seenAt)}`
          : "in the last 24 hours",
    changed: (i: ErrorIssue) =>
      i.state !== "resolved" &&
      i.state !== "ignored" &&
      (!!i.changed || !!held?.ids.has(i.id)),
    earlier: () =>
      held &&
      setHeld({
        ...held,
        since: new Date(Date.parse(held.since) - day).toISOString(),
      }),
  };
}

function MarkSeen() {
  const markSeen = useMarkErrorsSeen();
  useMountEffect(() => markSeen.mutate());
  return null;
}

type Item =
  | { at: number; key: string; issue: ErrorIssue }
  | { at: number; key: string; releases: ErrorRelease[] };

const hour = 3_600_000;

const fold = remembered("errors.fold", ["closed", "open"], "closed");

/**
 * When an issue changed: it began, it came back, or its spike's first
 * hour ended (or now, within that hour), so a spike sorts after a release
 * in the same hour.
 */
const changedAt = (i: ErrorIssue) =>
  i.spike
    ? Math.min(Date.parse(i.spike.since) + hour, Date.now())
    : Date.parse(i.regressed_at ?? i.first_seen);

/**
 * What changed (ADR 2026-12-18-errors-page-shows-what-changed): new
 * issues, ones that came back and ones that began to spike, newest first,
 * between the releases that went live in that time. Every other issue
 * folds into one line that opens the full table; the browser remembers
 * whether it is open.
 */
export function ChangesView({
  changes,
  filter,
  onFilter,
}: {
  changes: NonNullable<ReturnType<typeof useChanges>>;
  filter: ErrorFilter;
  onFilter: (next: ErrorFilter) => void;
}) {
  const { list, loading, since, changed, elsewhere, earlier } = changes;
  const [open, setOpen] = useState(() => fold.get() === "open" || !!filter.all);
  const show = (next: boolean) => {
    setOpen(next);
    fold.set(next ? "open" : "closed");
  };
  const issues = list.issues ?? [];
  const fresh = issues.filter(changed);
  const rest = issues.filter((i) => !changed(i));
  const items = feed(fresh, list.releases ?? []);
  return (
    <div
      className={`flex min-w-0 flex-col gap-3 ${loading ? "opacity-60" : ""}`}
      aria-busy={loading}
    >
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm">
        <span>
          {fresh.length ? (
            <span className="text-fail">{plural(fresh.length, "change")}</span>
          ) : (
            "No changes"
          )}{" "}
          {since}
        </span>
        <Button small title="Look a day further back" onClick={earlier}>
          Earlier
        </Button>
        {elsewhere === 0 && <MarkSeen />}
        {!!elsewhere && (
          <Button
            small
            onClick={() =>
              onFilter({
                ...filter,
                project: undefined,
                environment: undefined,
                service: undefined,
              })
            }
          >
            {elsewhere} more elsewhere
          </Button>
        )}
      </div>
      {items.length > 0 && (
        <ul className="border-t border-line">
          {items.map((it) =>
            "issue" in it ? (
              <IssueEvent key={it.key} at={it.at} issue={it.issue} />
            ) : (
              <ReleaseEvent
                key={it.key}
                at={it.at}
                releases={it.releases}
                after={
                  fresh.filter(
                    (i) =>
                      changedAt(i) >= it.at &&
                      it.releases.some(
                        (r) =>
                          i.project === r.project &&
                          i.environment === r.environment &&
                          i.service === r.service,
                      ),
                  ).length
                }
              />
            ),
          )}
        </ul>
      )}
      {rest.length > 0 && (
        <div className="mt-3">
          <button
            type="button"
            aria-expanded={open}
            onClick={() => show(!open)}
            className={`flex w-full items-center gap-2 border-t border-line py-3 text-left hover:bg-hover ${open ? "" : "border-b"}`}
          >
            <Icon name={open ? "chevronDown" : "chevronRight"} size={14} />
            <Fold rest={rest} more={fresh.length > 0} />
            <span aria-hidden className="btn sm ml-auto">
              {open ? "Hide" : "Show"}
            </span>
          </button>
          {open && <IssueTable issues={rest} withService={!filter.service} />}
        </div>
      )}
      {issues.length === 0 && (
        <p className="text-mut">
          {filter.all
            ? "No errors seen."
            : "No open errors. New ones show here as they happen."}
        </p>
      )}
      <ListFoot
        list={list}
        filter={filter}
        onFilter={(next) => {
          if (next.all) show(true);
          onFilter(next);
        }}
      />
    </div>
  );
}

/**
 * The changed issues and the releases, newest first; releases that went
 * live within minutes of each other with no change between them share a
 * line, as a deploy of several services does.
 */
function feed(fresh: ErrorIssue[], releases: ErrorRelease[]): Item[] {
  const events = [
    ...fresh.map((i) => ({ at: changedAt(i), issue: i })),
    ...releases.map((r) => ({ at: Date.parse(r.live_at), release: r })),
  ].sort((a, b) => b.at - a.at);
  const out: Item[] = [];
  for (const e of events) {
    const last = out.at(-1);
    if ("issue" in e) out.push({ ...e, key: `i${e.issue.id}` });
    else if (last && "releases" in last && last.at - e.at <= together) {
      last.releases.push(e.release);
      last.at = e.at;
    } else
      out.push({
        at: e.at,
        key: `r${e.release.project}/${e.release.environment}/${e.release.service}/${e.release.number}`,
        releases: [e.release],
      });
  }
  return out;
}

const together = 10 * 60_000;

/** The fold's line: how many open issues, of which kinds, and their day. */
function Fold({ rest, more }: { rest: ErrorIssue[]; more: boolean }) {
  const open = rest.filter(
    (i) => i.state !== "resolved" && i.state !== "ignored",
  );
  const count = (pick: (i: ErrorIssue) => boolean) => open.filter(pick).length;
  const kinds = [
    { n: count((i) => !!i.spike), word: "spiking", tone: "text-fail" },
    {
      n: count((i) => !i.spike && i.state === "new"),
      word: "new",
      tone: "text-fail",
    },
    {
      n: count((i) => !i.spike && i.state === "regressed"),
      word: "back",
      tone: "text-warn-text",
    },
    {
      n: count((i) => !i.spike && i.state === "ongoing"),
      word: "ongoing",
      tone: "",
    },
    { n: rest.length - open.length, word: "resolved or ignored", tone: "" },
  ].filter((k) => k.n > 0);
  const total = open.reduce((n, i) => n + lastDay(i), 0);
  return (
    <span className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-0.5">
      <span className="font-semibold">
        {more
          ? plural(open.length, "more open issue", "more open issues")
          : plural(open.length, "open issue")}
      </span>
      <span className="text-xs text-mut">
        {kinds.map((k, x) => (
          <span key={k.word}>
            {x > 0 && " · "}
            <span className={k.tone}>
              {k.n} {k.word}
            </span>
          </span>
        ))}
        {total > 0 && ` · ${total.toLocaleString("en-US")} errors in 24 h`}
      </span>
    </span>
  );
}

/** "14:02" today, "Wed 14:02" before. */
function when(ms: number) {
  const iso = new Date(ms).toISOString();
  return new Date(ms).toDateString() === new Date().toDateString()
    ? clock(iso)
    : `${new Date(ms).toLocaleDateString("en", { weekday: "short" })} ${clock(iso)}`;
}

const row =
  "grid grid-cols-[64px_minmax(0,1fr)] gap-x-3 border-b border-soft sm:grid-cols-[72px_minmax(0,1fr)_72px_auto]";

function IssueEvent({ at, issue: i }: { at: number; issue: ErrorIssue }) {
  const org = useOrg();
  const resolve = useResolveError();
  const [label, tone] = i.spike
    ? [spikeText(i), "text-fail"]
    : i.state === "regressed"
      ? [
          i.last_release ? `back in r${i.last_release}` : "back",
          "text-warn-text",
        ]
      : [i.first_release ? `new in r${i.first_release}` : "new", "text-fail"];
  return (
    <li className={`${row} items-center py-2`}>
      <span className="self-baseline font-mono text-xs text-mut tabular-nums">
        {when(at)}
      </span>
      <div className="min-w-0">
        <div className="flex min-w-0 gap-2 text-xs">
          <span className={`shrink-0 ${tone}`}>{label}</span>
          <span className="truncate font-mono text-sec">
            {i.project}/{i.service}
            {i.environment !== "production" && (
              <span className="ml-1.5 font-sans text-faint">
                {i.environment}
              </span>
            )}
          </span>
        </div>
        <Link
          to="/$org/errors/$id"
          params={{ org, id: String(i.id) }}
          className="block truncate text-fg no-underline hover:underline"
          title={i.title}
        >
          {i.title}
        </Link>
        {i.culprit && (
          <span className="block truncate font-mono text-xs text-faint">
            {i.culprit}
          </span>
        )}
      </div>
      <span className="hidden sm:block">
        <Spark trend={i.trend ?? []} state={i.spike ? "new" : i.state} />
      </span>
      <span className="col-start-2 flex items-center gap-1.5 pt-1.5 sm:col-start-auto sm:pt-0">
        <ErrorText error={resolve.error} />
        <Button
          small
          disabled={resolve.isPending}
          title="Mark it fixed; it comes back as regressed if it happens again"
          onClick={() => resolve.mutate(i.id)}
        >
          Resolve
        </Button>
        <IgnoreMenu issue={i} small />
      </span>
    </li>
  );
}

function ReleaseEvent({
  at,
  releases,
  after,
}: {
  at: number;
  releases: ErrorRelease[];
  after: number;
}) {
  const org = useOrg();
  return (
    <li className={`${row} py-1.5 text-xs text-mut`}>
      <span className="font-mono tabular-nums">{when(at)}</span>
      <span className="min-w-0 sm:col-span-3">
        {releases.slice(0, 4).map((r, x) => (
          <span key={`${r.project}/${r.environment}/${r.service}/${r.number}`}>
            {x > 0 && " · "}
            <Link
              to="/$org/$project/$environment/$service/releases/$number"
              params={{
                org,
                project: r.project,
                environment: r.environment,
                service: r.service,
                number: String(r.number),
              }}
              className="font-mono whitespace-nowrap text-sec"
            >
              {r.project}/{r.service} r{r.number}
            </Link>
            {r.environment !== "production" && ` in ${r.environment}`}
          </span>
        ))}
        {releases.length > 4 && ` and ${releases.length - 4} more`} went live
        {after > 0 && ` · ${plural(after, "change")} since`}
      </span>
    </li>
  );
}
