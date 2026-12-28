import { useQuery } from "@tanstack/react-query";
import { type KeyboardEvent, useMemo, useRef, useState } from "react";
import { useSeesPlatform } from "../data/queries";
import { openHelp } from "../features/help/open";
import { copyText } from "../ui/copyText";
import { useMountEffect } from "../ui/hooks";
import { ErrorText } from "../ui/kit";
import { toneText } from "../ui/status";
import {
  type Command,
  type Match,
  matchCommands,
  recentIds,
  rememberCommand,
  useCommands,
} from "./commands";
import { modKey } from "./keys";
import { PaletteFrame } from "./PaletteFrame";

type Row = Match & { group: string };

type HelpSearch = typeof import("../features/help/search");

function useHelpSearch(wanted: boolean) {
  const { data } = useQuery({
    queryKey: ["help-search"],
    queryFn: (): Promise<HelpSearch> => import("../features/help/search"),
    enabled: wanted,
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    structuralSharing: false,
  });
  return data ?? null;
}

function helpRows(
  help: HelpSearch | null,
  query: string,
  operator: boolean,
): Row[] {
  if (!help) return [];
  return help
    .matchTopics(query, operator)
    .slice(0, 3)
    .map((m) => ({
      group: "Help",
      score: m.score,
      command: {
        id: `help:${m.id}`,
        group: "Go to",
        label: `Help: ${m.title}`,
        cli: "?",
        weight: -1,
        run: () => openHelp(m.id),
      },
    }));
}

/**
 * The command palette with its results. Its code loads on first use:
 * palette.tsx opens it and holds what was typed meanwhile.
 */
export default function PaletteDialog({
  query,
  onQuery,
  onClose,
}: {
  query: string;
  onQuery: (query: string) => void;
  onClose: () => void;
}) {
  const commands = useCommands();
  const [index, setIndex] = useState(0);
  const [error, setError] = useState<Error | null>(null);
  const [busy, setBusy] = useState(false);
  const [armed, setArmed] = useState<string | null>(null);

  const help = useHelpSearch(query !== "");
  const operator = useSeesPlatform();
  const rows = useMemo((): Row[] => {
    const matches = matchCommands(commands, query).map((m) => ({
      ...m,
      group: m.command.group,
    }));
    if (query) return [...matches, ...helpRows(help, query, operator)];
    const recent = recentIds().flatMap((id) => {
      const command = commands.find((c) => c.id === id);
      return command ? [{ command, score: 0, group: "Recent" }] : [];
    });
    const seen = new Set(recent.map((r) => r.command.id));
    const rest = matches.filter((m) => !seen.has(m.command.id));
    return [
      ...recent.filter((r) => r.command.group === "Go to"),
      ...rest.filter((m) => m.group === "Go to"),
      ...recent
        .filter((r) => r.command.group !== "Go to")
        .map((r) => ({ ...r, group: r.command.group })),
      ...rest.filter((m) => m.group !== "Go to"),
    ];
  }, [commands, query, help, operator]);
  const selected = rows[Math.min(index, rows.length - 1)];

  const closed = useRef(false);
  useMountEffect(() => {
    closed.current = false;
    return () => {
      closed.current = true;
    };
  });

  async function run(command: Command | undefined) {
    if (!command || busy) return;
    if (asks(command) && armed !== command.id) {
      setArmed(command.id);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      rememberCommand(command.id);
      await command.load?.();
      if (closed.current) return;
      await command.run();
      onClose();
    } catch (e) {
      setError(e instanceof Error ? e : new Error(String(e)));
      setBusy(false);
    }
  }

  function onKeyDown(event: KeyboardEvent) {
    const move = (delta: number) => {
      event.preventDefault();
      setIndex((i) => (i + delta + rows.length) % Math.max(1, rows.length));
    };
    if (event.key === "ArrowDown") move(1);
    else if (event.key === "ArrowUp") move(-1);
    else if (event.key === "Enter") {
      event.preventDefault();
      run(selected?.command);
    } else if (
      (event.metaKey || event.ctrlKey) &&
      event.key === "c" &&
      selected?.command.cli.startsWith("dock") &&
      !window.getSelection()?.toString()
    ) {
      event.preventDefault();
      void copyText(selected.command.cli);
    }
  }

  const optionId = (i: number) => `palette-option-${i}`;
  const selectedIndex = selected ? rows.indexOf(selected) : -1;
  return (
    <PaletteFrame
      query={query}
      onQuery={(q) => {
        onQuery(q);
        setIndex(0);
        setArmed(null);
      }}
      active={selectedIndex >= 0 ? optionId(selectedIndex) : undefined}
      onKeyDown={onKeyDown}
      onClose={onClose}
    >
      <div
        id="palette-list"
        role="listbox"
        aria-label="Results"
        className="max-h-[56vh] overflow-auto pb-1"
      >
        {rows.length === 0 && (
          <div className="px-4 py-3 text-mut">No matches</div>
        )}
        {rows.map((row, i) => (
          <div key={`${row.group}:${row.command.id}`}>
            {rows[i - 1]?.group !== row.group && (
              <div className="px-4 pt-2.5 pb-1 text-2xs font-medium text-faint">
                {row.group}
              </div>
            )}
            <Item
              id={optionId(i)}
              command={row.command}
              selected={row === selected}
              onHover={() => {
                if (i !== selectedIndex) setArmed(null);
                setIndex(i);
              }}
              onRun={() => run(row.command)}
            />
          </div>
        ))}
      </div>

      {armed && armed === selected?.command.id && (
        <div
          role="alert"
          className="flex items-center gap-2 border-t border-warn-edge bg-stage-bg px-4 py-2.5 text-xs text-warn-text"
        >
          <span className="font-semibold">{selected.command.label}?</span>
          <span>A new release with that one's image and config.</span>
          <span className="ml-auto">
            <kbd>↵</kbd> again to confirm
          </span>
        </div>
      )}
      <div className="flex flex-wrap gap-x-[18px] gap-y-1.5 border-t border-line px-4 py-2.5 text-xs text-faint">
        <span className="contents pointer-coarse:hidden">
          <span>
            <kbd>↑</kbd> <kbd>↓</kbd> move
          </span>
          <span>
            <kbd>↵</kbd> run
          </span>
          <span>
            <kbd>{modKey.trim()}C</kbd> copy command
          </span>
        </span>
        <ErrorText error={error} />
        <button
          type="button"
          className="ml-auto hover:text-fg"
          onClick={onClose}
        >
          <kbd>esc</kbd> Close
        </button>
      </div>
    </PaletteFrame>
  );
}

const reveal = (el: HTMLElement | null) =>
  el?.scrollIntoView({ block: "nearest" });

function Item({
  id,
  command,
  selected,
  onHover,
  onRun,
}: {
  id: string;
  command: Command;
  selected: boolean;
  onHover: () => void;
  onRun: () => void;
}) {
  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: keys go through the combobox input
    <div
      id={id}
      role="option"
      aria-selected={selected}
      ref={selected ? reveal : undefined}
      tabIndex={-1}
      onMouseMove={onHover}
      onClick={onRun}
      className={`mx-1 flex cursor-pointer flex-wrap items-baseline gap-x-3.5 gap-y-0.5 rounded-ctl px-3 py-[7px] ${
        selected
          ? "bg-sel text-fg shadow-[inset_2px_0_0_var(--color-fg)]"
          : "text-sec hover:bg-hover"
      }`}
    >
      <span>
        <Label text={command.label} strong={command.strong} />
      </span>
      {command.note && (
        <span className={`text-xs ${toneText[command.note.tone]}`}>
          {command.note.text}
        </span>
      )}
      <span
        className={`ml-auto font-mono text-2xs ${selected ? "text-sec" : "text-faint"}`}
      >
        {command.cli}
      </span>
    </div>
  );
}

const asks = (command: Command) => command.id.startsWith("rollback:");

function Label({ text, strong }: { text: string; strong?: string }) {
  return text.split(/(\s+)/).map((word, i) =>
    word === strong ? (
      <b key={i} className="font-semibold">
        {word}
      </b>
    ) : /^r\d+$/.test(word) ? (
      <span key={i} className="font-mono">
        {word}
      </span>
    ) : (
      word
    ),
  );
}
