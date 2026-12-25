import {
  Fragment,
  memo,
  type ReactNode,
  useCallback,
  useEffectEvent,
  useMemo,
  useRef,
  useState,
} from "react";
import { type LogStream, useBuildLog, useServiceLogs } from "../../data/live";
import { LOG_CAP } from "../../data/logsPath";
import { useReleaseHistory, useService } from "../../data/queries";
import type { LogLine, ServiceRef } from "../../data/types";
import { useShortcuts } from "../../shell/keys";
import { clockSec, since } from "../../ui/format";
import {
  useChanged,
  useEventListener,
  useMountEffect,
  useResizeObserver,
} from "../../ui/hooks";
import { CopyButton } from "../../ui/kit";
import { releaseState, servingState } from "../../ui/status";
import { releaseAt } from "../monitor/signals";
import { carryLevels, type LogLevel, logLevel, namedLevel } from "./logLevel";
import { type ParsedLog, parseLog } from "./logParse";
import { wentLive } from "./releaseMarkers";

export type LogFilter = {
  /** A release's output; null follows the active release. */
  release: number | null;
  /** Build output instead of container output. */
  build: boolean;
  /** Only the lines logLevel reads as this level; null for all. */
  level: "warn" | "error" | null;
  /** Text, or /regex/. */
  query: string;
  /** Keep the newest line in view. */
  follow: boolean;
  /** Lines of backlog to start with; 0 for all (`dock logs -n`). */
  tail: number;
  /**
   * Every line of this stretch of time (ms, the end exclusive) instead of
   * the newest ones; null follows the output.
   */
  during: readonly [from: number, to: number] | null;
};

export const noFilter: LogFilter = {
  release: null,
  build: false,
  level: null,
  query: "",
  follow: true,
  tail: 500,
  during: null,
};

const tails = [100, 500, 2000, 0];
const levels = [
  [null, "All"],
  ["warn", "Warn"],
  ["error", "Error"],
] as const;

const VISIBLE = 500;

const OPEN_CAP = 20;

/** Lines per block: a block off screen costs no layout or paint. */
const BLOCK = 50;

/** A closed row's height in the table, and an unwrapped build line's, px. */
const ROW_PX = 28.5;
const BUILD_ROW_PX = 20.4;

const timeKeys = new Set(["time", "ts", "timestamp", "@timestamp"]);

const cols = (
  <colgroup>
    <col className="w-[calc(9ch+2.5rem)] font-mono text-xs" />
    <col className="w-[8ch] font-mono text-xs" />
    <col className="w-full sm:w-[45%]" />
    <col />
  </colgroup>
);

type Row = {
  line: LogLine;
  text: string;
  stream: string;
  level: LogLevel;
  log: ParsedLog;
};

const read = new WeakMap<LogLine, Row>();
function rowOf(line: LogLine): Row {
  let row = read.get(line);
  if (!row) {
    const log = parseLog(line.text);
    const named = log.level === null ? undefined : namedLevel(log.level);
    row = {
      line,
      text: line.text,
      stream: line.stream,
      level: named === undefined ? logLevel(line.text) : named,
      log,
    };
    read.set(line, row);
  }
  return row;
}

const carried = new WeakMap<Row, Row>();
function withLevel(row: Row, level: LogLevel): Row {
  if (row.level === level) return row;
  let next = carried.get(row);
  if (next?.level !== level) {
    next = { ...row, level };
    carried.set(row, next);
  }
  return next;
}

/**
 * Splits rows, oldest first, into blocks of BLOCK stream lines. A line
 * keeps its block as others arrive and fall off, so its row never remounts.
 */
function blocksOf(rows: Row[]) {
  const blocks: { id: number; rows: Row[] }[] = [];
  for (const row of rows) {
    const id = Math.floor(row.line.n / BLOCK);
    const last = blocks.at(-1);
    if (last?.id === id) last.rows.push(row);
    else blocks.push({ id, rows: [row] });
  }
  return blocks;
}

function matcher(query: string): (text: string) => boolean {
  const regex = /^\/(.+)\/([a-z]*)$/.exec(query);
  if (regex?.[1]) {
    try {
      const re = new RegExp(regex[1], regex[2] || "i");
      return (text) => re.test(text);
    } catch {
      return () => false;
    }
  }
  const needle = query.toLowerCase();
  return (text) => text.toLowerCase().includes(needle);
}

const toEnd = () =>
  window.scrollTo({ top: document.documentElement.scrollHeight });

/**
 * A service's logs: a switch between the deploy in flight, the serving
 * release and the build, a picker for earlier releases whose output was
 * kept, a text or /regex/ filter and a level switch over a table of lines
 * split into time, level, message and fields (a click opens every field).
 * The window scrolls it: following keeps the newest line in view,
 * scrolling up pauses that and scrolling to the end resumes it.
 */
export function LogsPane({
  serviceRef: ref,
  filter,
  onFilter,
  cli,
}: {
  serviceRef: ServiceRef;
  filter: LogFilter;
  onFilter: (next: LogFilter) => void;
  /** The same view from a terminal, shown with a copy button. */
  cli: string;
}) {
  const { service, deploying } = useService(ref);
  const releases = useReleaseHistory(ref);
  const input = useRef<HTMLInputElement>(null);
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());

  const active = service.active_release ?? null;
  const release =
    filter.release ??
    (filter.build
      ? (deploying?.number ?? releases[0]?.number ?? null)
      : (deploying?.number ?? active));
  const liveNumber = deploying?.number ?? active;
  const live = release === active || release === deploying?.number;
  const during = filter.build ? null : filter.during;
  const app = useServiceLogs(
    ref,
    filter.build ? null : release,
    during
      ? {
          tail: 0,
          since: new Date(during[0]).toISOString(),
          until: new Date(during[1]).toISOString(),
          follow: false,
        }
      : { tail: filter.tail, follow: live },
  );
  const earlier = releases.filter(
    (r) =>
      r.number !== active &&
      r.number !== deploying?.number &&
      (r.logs_kept || r.number === filter.release),
  );
  const build = useBuildLog(ref, filter.build ? release : null);
  const stream: LogStream = filter.build ? build : app;
  const followable = (live || filter.build) && !during;

  useShortcuts([
    {
      key: "f",
      label: "follow",
      run: () => follow(!filter.follow),
    },
    { key: "/", run: () => input.current?.focus() },
  ]);

  const { shown, counts } = useMemo(() => {
    const matches = filter.query ? matcher(filter.query) : null;
    const counts = { all: 0, warn: 0, error: 0 };
    const out: Row[] = [];
    const read = stream.lines.map(rowOf);
    const levels = carryLevels(read.toReversed());
    for (const [i, plain] of read.entries()) {
      if (matches && !matches(plain.text)) continue;
      const row = withLevel(plain, levels[read.length - 1 - i] ?? null);
      counts.all++;
      if (row.level) counts[row.level]++;
      if (filter.level && row.level !== filter.level) continue;
      if (out.length < VISIBLE) out.push(row);
    }
    return { shown: out.reverse(), counts };
  }, [stream.lines, filter.level, filter.query]);

  const blocks = useMemo(() => blocksOf(shown), [shown]);

  const [mark, setMark] = useState<string | undefined>();
  if (useChanged(filter.follow))
    setMark(filter.follow ? undefined : stream.lines[0]?.key);
  if (useChanged(`${release} ${filter.build}`)) setMark(undefined);
  const markAt = mark ? stream.lines.findIndex((l) => l.key === mark) : -1;
  const evicted = mark !== undefined && markAt < 0;
  const fresh = evicted ? stream.lines.length : Math.max(markAt, 0);

  const settled = useRef(0);
  const settleNow = useEffectEvent(() => {
    settled.current = 0;
    if (filter.follow && followable) toEnd();
  });
  const settle = useEffectEvent(() => {
    settled.current ||= requestAnimationFrame(() => settleNow());
  });
  const pane = useResizeObserver<HTMLDivElement>(settle);
  const [shownAt, setShownAt] = useState(0);
  if (useChanged(shown)) setShownAt((n) => n + 1);
  const linesChanged = useCallback((el: HTMLSpanElement | null) => {
    if (el) settle();
  }, []);
  const follow = (on: boolean) => {
    onFilter({ ...filter, follow: on });
    if (on) toEnd();
  };

  const frame = useRef(0);
  useEventListener(
    window,
    "scroll",
    () => {
      frame.current ||= requestAnimationFrame(() => {
        frame.current = 0;
        const doc = document.documentElement;
        const atEnd =
          window.innerHeight + window.scrollY >= doc.scrollHeight - 4;
        if (followable && atEnd !== filter.follow) {
          onFilter({ ...filter, follow: atEnd });
        }
      });
    },
    { passive: true },
  );
  useMountEffect(() => () => {
    cancelAnimationFrame(frame.current);
    cancelAnimationFrame(settled.current);
    frame.current = 0;
    settled.current = 0;
  });

  const toggle = useCallback(
    (key: string) =>
      setOpen((was) => {
        const next = new Set(was);
        if (!next.delete(key)) next.add(key);
        for (const old of next) {
          if (next.size <= OPEN_CAP) break;
          next.delete(old);
        }
        return next;
      }),
    [],
  );

  const tabs = [
    ...(deploying
      ? [{ n: deploying.number, label: `r${deploying.number}` }]
      : []),
    ...(active
      ? [
          {
            n: active,
            label: `r${active} ${servingState(service).label.replace(/,.*/, "")}`,
          },
        ]
      : []),
  ];

  const started =
    during &&
    wentLive(releases).find(
      (l) => l.release.number === release && l.t > during[0] && l.t < during[1],
    );
  const earlierHere =
    during && started && releaseAt(releases, [during[0], started.t]);
  const note =
    started && earlierHere ? (
      <div className="font-sans text-mut">
        r{release} went live {clockSec(new Date(started.t).toISOString())}.
        Before that it was r{earlierHere.number}:{" "}
        <button
          type="button"
          className="btn sm"
          onClick={() => onFilter({ ...filter, release: earlierHere.number })}
        >
          Show r{earlierHere.number}'s lines
        </button>
      </div>
    ) : !live && !filter.build ? (
      <div className="text-mut">Release {release}, kept history</div>
    ) : null;
  const unread = !filter.build && stream.lines.length === 0;
  const empty = stream.error ? (
    service.stopped_at && release === active && unread ? (
      <div className="text-mut">
        Stopped: no container runs. Start it to see its output.
      </div>
    ) : deploying && release === deploying.number && unread ? (
      <div className="text-mut">Waiting for the container to start.</div>
    ) : (
      <div className="text-fail">{stream.error}</div>
    )
  ) : shown.length === 0 ? (
    <div className="text-mut">
      {release === null
        ? "Not deployed yet."
        : stream.live
          ? "Waiting for output."
          : filter.query || filter.level || during
            ? "No lines match."
            : "No output."}
    </div>
  ) : null;

  return (
    <div ref={pane} className="flex flex-1 flex-col">
      <div className="z-[5] border-b border-line bg-page md:sticky md:top-[calc(var(--shell-top)+var(--service-top,112px)+var(--monitor-stuck,0px))]">
        <div className="mx-auto w-full max-w-page px-4 sm:px-7">
          <div className="flex flex-wrap items-center gap-x-3.5 gap-y-2 py-2.5">
            <fieldset aria-label="Source" className="seg font-mono text-2xs">
              {tabs.map((tab) => (
                <button
                  key={tab.n}
                  type="button"
                  aria-pressed={!filter.build && release === tab.n}
                  onClick={() =>
                    onFilter({
                      ...filter,
                      build: false,
                      release:
                        tab.n === active && !deploying && !during
                          ? null
                          : tab.n,
                    })
                  }
                >
                  {tab.label}
                </button>
              ))}
              <button
                type="button"
                aria-pressed={filter.build}
                onClick={() => onFilter({ ...filter, build: !filter.build })}
              >
                build
              </button>
            </fieldset>
            {earlier.length > 0 && (
              <select
                aria-label="Release"
                title="dock logs -r N: an earlier release's output, kept after its container was removed"
                value={live ? "" : (release ?? "")}
                onChange={(e) =>
                  onFilter({
                    ...filter,
                    release: e.target.value
                      ? Number(e.target.value)
                      : during
                        ? liveNumber
                        : null,
                  })
                }
                className="field min-h-[24px] py-0.5 font-mono text-2xs"
              >
                <option value="">
                  {liveNumber ? `Live (release ${liveNumber})` : "Live"}
                </option>
                {earlier.map((r) => (
                  <option key={r.number} value={r.number}>
                    r{r.number} {releaseState(r.status).label}{" "}
                    {since(r.finished_at ?? r.created_at)}
                  </option>
                ))}
              </select>
            )}
            <label className="flex flex-[1_1_200px] items-center gap-1.5">
              <span className="sr-only">Filter</span>
              <input
                ref={input}
                value={filter.query}
                onChange={(e) => onFilter({ ...filter, query: e.target.value })}
                onKeyDown={(e) => {
                  if (e.key === "Escape") e.currentTarget.blur();
                }}
                placeholder="Filter: text or /regex/"
                className="field min-w-0 flex-1 py-1 font-mono text-xs"
              />
            </label>
            <fieldset aria-label="Level" className="seg">
              {levels.map(([level, label]) => (
                <button
                  key={label}
                  type="button"
                  aria-pressed={filter.level === level}
                  onClick={() => onFilter({ ...filter, level })}
                >
                  {label}
                  <span
                    className={`ml-1.5 font-mono ${level === "warn" ? "text-warn-text" : level === "error" ? "text-fail" : "text-mut"}`}
                  >
                    {counts[level ?? "all"]}
                  </span>
                </button>
              ))}
            </fieldset>
            {!filter.build && !during && (
              <select
                aria-label="Backlog lines"
                title={`dock logs -n; the view keeps the newest ${LOG_CAP}`}
                value={filter.tail}
                onChange={(e) =>
                  onFilter({ ...filter, tail: Number(e.target.value) })
                }
                className="field min-h-[24px] py-0.5 text-xs"
              >
                {tails.map((n) => (
                  <option key={n} value={n}>
                    {n ? `last ${n}` : "all lines"}
                  </option>
                ))}
              </select>
            )}
            {followable && (
              <button
                type="button"
                aria-pressed={filter.follow}
                onClick={() => follow(!filter.follow)}
                className="flex items-center gap-1.5 text-xs text-sec hover:text-fg"
              >
                <span className={filter.follow ? "text-ok" : "text-mut"}>
                  ●
                </span>
                {filter.follow ? "Following" : "Paused"} <kbd>F</kbd>
              </button>
            )}
          </div>
          {!filter.build && shown.length > 0 && (
            <table className="-mx-4 w-[calc(100%+2rem)] table-fixed sm:-mx-7 sm:w-[calc(100%+3.5rem)]">
              {cols}
              <thead>
                <tr>
                  <th className="border-0 py-1.5 pl-4 sm:pl-7">Time</th>
                  <th className="border-0 py-1.5">Level</th>
                  <th className="border-0 py-1.5">Message</th>
                  <th className="hidden border-0 py-1.5 sm:table-cell">
                    Fields
                  </th>
                </tr>
              </thead>
            </table>
          )}
        </div>
      </div>
      {(note || empty) && (
        <div className="mx-auto w-full max-w-page px-4 pt-3 font-mono text-xs sm:px-7">
          {note}
          {empty}
        </div>
      )}
      {filter.build ? (
        <div className="mx-auto w-full max-w-page py-2.5 font-mono text-xs leading-[1.7] sm:px-4">
          {blocks.map((block) => (
            <LogBlock key={block.id} height={block.rows.length * BUILD_ROW_PX}>
              {block.rows.map((row) => (
                <LogRow key={row.line.key} line={row.line} />
              ))}
            </LogBlock>
          ))}
        </div>
      ) : (
        shown.length > 0 && (
          <div
            role="log"
            aria-label={`r${release} logs`}
            className="mx-auto w-full max-w-page"
          >
            {blocks.map((block) => (
              <LogBlock key={block.id} height={block.rows.length * ROW_PX}>
                <table className="table-fixed font-mono text-xs">
                  {cols}
                  <tbody>
                    {block.rows.map((row) => (
                      <LogTableRow
                        key={row.line.key}
                        row={row}
                        open={open.has(row.line.key)}
                        onToggle={toggle}
                      />
                    ))}
                  </tbody>
                </table>
              </LogBlock>
            ))}
          </div>
        )
      )}
      <span key={shownAt} ref={linesChanged} hidden />
      <div className="flex-1" />
      <div className="sticky bottom-0 border-t border-line bg-page text-xs text-mut">
        <div className="relative mx-auto flex w-full max-w-page items-center gap-3.5 px-4 py-1.5 sm:px-7">
          {followable && !filter.follow && shown.length > 0 && (
            <button
              type="button"
              onClick={() => follow(true)}
              className="btn pri sm absolute right-4 -top-12 rounded-full sm:right-7"
            >
              ↓{" "}
              {fresh > 0
                ? `${fresh}${evicted ? "+" : ""} new ${fresh === 1 ? "line" : "lines"}`
                : "Newest"}
            </button>
          )}
          <span>
            {shown.length === VISIBLE
              ? `The newest ${VISIBLE} lines`
              : `${shown.length} ${shown.length === 1 ? "line" : "lines"}`}
          </span>
          <code className="ml-auto min-w-0 truncate font-mono text-2xs">
            {cli}
          </code>
          <CopyButton text={cli} />
        </div>
      </div>
    </div>
  );
}

/**
 * A run of log lines the browser skips while it is off screen; Ctrl+F and
 * selecting still reach them. `height` is its size until it first shows.
 */
function LogBlock({
  height,
  children,
}: {
  height: number;
  children: ReactNode;
}) {
  return (
    <div
      className="[content-visibility:auto]"
      style={{ containIntrinsicBlockSize: `auto ${height}px` }}
    >
      {children}
    </div>
  );
}

const LogTableRow = memo(function LogTableRow({
  row: { line, level, log },
  open,
  onToggle,
}: {
  row: Row;
  open: boolean;
  onToggle: (key: string) => void;
}) {
  const structured = log.fields.length > 0 || log.level !== null;
  const word = log.level ?? level ?? "";
  const rule =
    level === "error"
      ? "shadow-[inset_2px_0_0_var(--color-fail)]"
      : level === "warn"
        ? "shadow-[inset_2px_0_0_var(--color-warn)]"
        : "";
  const cell = "py-0.5 leading-[1.6]";
  return (
    <>
      <tr
        onClick={() =>
          getSelection()?.isCollapsed !== false && onToggle(line.key)
        }
        className={`cursor-pointer hover:bg-hover ${open ? "bg-sel" : level === "error" ? "bg-fail-bg/50" : ""}`}
      >
        <td className={`${cell} pl-4 sm:pl-7 ${rule}`}>
          <button
            type="button"
            aria-expanded={open}
            onClick={(e) => {
              e.stopPropagation();
              onToggle(line.key);
            }}
            className="text-mut"
          >
            {line.time ? clockSec(line.time) : "·"}
          </button>
        </td>
        <td
          className={`${cell} uppercase ${level === "error" ? "text-fail" : level === "warn" ? "text-warn" : "text-mut"}`}
        >
          {word}
        </td>
        {structured ? (
          <>
            <td className={`${cell} truncate text-fg`}>{log.msg}</td>
            <td
              className={`${cell} hidden truncate pr-4 sm:table-cell sm:pr-7`}
            >
              {log.fields
                .filter(([key]) => !timeKeys.has(key))
                .map(([key, value], i) => (
                  <Fragment key={key + i}>
                    {i > 0 && " "}
                    <span className="text-mut">{key}=</span>
                    <span className="text-sec">
                      {/\s/.test(value) && !/^[[{]/.test(value)
                        ? JSON.stringify(value)
                        : value}
                    </span>
                  </Fragment>
                ))}
            </td>
          </>
        ) : (
          <td
            colSpan={2}
            className={`${cell} truncate whitespace-nowrap pr-4 text-fg sm:pr-7`}
          >
            {line.text}
          </td>
        )}
      </tr>
      {open && (
        <tr>
          <td
            colSpan={4}
            className="bg-panel py-2.5 pr-4 pl-4 sm:pr-7 sm:pl-[calc(17ch+2.5rem)]"
          >
            {structured && (
              <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-0.5">
                {log.msg && (
                  <>
                    <dt className="text-mut">msg</dt>
                    <dd className="break-words whitespace-pre-wrap text-fg">
                      {log.msg}
                    </dd>
                  </>
                )}
                {log.fields.map(([key, value], i) => (
                  <Fragment key={key + i}>
                    <dt className="text-mut">{key}</dt>
                    <dd className="break-words whitespace-pre-wrap text-fg">
                      {value}
                    </dd>
                  </Fragment>
                ))}
              </dl>
            )}
            <div
              className={`break-words whitespace-pre-wrap ${structured ? "mt-2 text-mut" : "text-fg"}`}
            >
              {line.text}
            </div>
            <div className="mt-2 flex items-center gap-3.5 font-sans">
              <CopyButton text={line.text} label="Copy line" />
              {line.time && (
                <span className="text-mut">
                  {new Date(line.time).toLocaleString()} · {line.stream}
                </span>
              )}
            </div>
          </td>
        </tr>
      )}
    </>
  );
});

/**
 * One log line as it came, wrapped under its time, with WARN and ERROR
 * words colored: build output, and a failed release's last lines. A
 * line logLevel reads as an error gets a red rule and tint, a warning an
 * amber one. Quiet drops the tint, for a block that is already about a
 * failure.
 */
export const LogRow = memo(function LogRow({
  line,
  quiet,
}: {
  line: LogLine;
  quiet?: boolean;
}) {
  const level = quiet ? null : logLevel(line.text);
  const parts = line.text.split(/\b(WARN(?:ING)?|ERROR|FATAL|PANIC)\b/);
  return (
    <div
      className={`border-l-2 pr-3 pl-[calc(0.75rem+9ch)] -indent-[9ch] break-words whitespace-pre-wrap ${level === "error" ? "border-fail bg-fail-bg" : level === "warn" ? "border-warn bg-warn-bg" : "border-transparent"}`}
    >
      {line.time && <span className="text-faint">{clockSec(line.time)} </span>}
      {parts.map((part, i) =>
        i % 2 === 1 ? (
          <span
            key={i}
            className={part.startsWith("WARN") ? "text-warn" : "text-fail"}
          >
            {part}
          </span>
        ) : (
          part
        ),
      )}
    </div>
  );
});
