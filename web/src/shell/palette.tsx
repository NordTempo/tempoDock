import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type KeyboardEvent,
  type ReactNode,
  use,
  useMemo,
  useState,
} from "react";
import { useSeesPlatform } from "../data/queries";
import { CreateHost } from "../features/create/open";
import { DeployHost } from "../features/deploy/start";
import { openHelp } from "../features/help/open";
import { Dialog } from "../ui/Dialog";
import { useRestoreFocus } from "../ui/hooks";
import { Icon } from "../ui/icons";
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
import { ConfirmHost } from "./confirmHost";
import { modKey, useKeydown } from "./keys";
import { useCurrentContext } from "./location";

/** Opens the command palette, optionally with a query typed in. */
const PaletteContext = createContext<(query?: string) => void>(() => {});

export const usePalette = () => use(PaletteContext);

/**
 * Owns the palette's open state and the global Cmd+K / Ctrl+K binding,
 * and hosts the create and Deploy windows the palette (and pages) open.
 */
export function PaletteProvider({ children }: { children: ReactNode }) {
  const [query, setQuery] = useState<string | null>(null);
  useKeydown((event) => {
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
      event.preventDefault();
      setQuery((q) => (q === null ? "" : null));
    }
  });
  return (
    <PaletteContext value={(q = "") => setQuery(q)}>
      {children}
      {query !== null && (
        <Palette initial={query} onClose={() => setQuery(null)} />
      )}
      <CreateHost />
      <DeployHost />
      <ConfirmHost />
    </PaletteContext>
  );
}

type Row = Match & { group: string };

type HelpSearch = typeof import("../features/help/search");

/**
 * The help topics' search, loaded once something is typed: the topics
 * stay out of the shell's bundle (they load with the help panel).
 */
function useHelpSearch(wanted: boolean) {
  const { data } = useQuery({
    queryKey: ["help-search"],
    queryFn: (): Promise<HelpSearch> => import("../features/help/search"),
    enabled: wanted,
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    // A module, not data to compare.
    structuralSharing: false,
  });
  return data ?? null;
}

/** The best three help topics for the query, as rows that open them. */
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

function Palette({
  initial,
  onClose,
}: {
  initial: string;
  onClose: () => void;
}) {
  const commands = useCommands({ withHistory: true });
  const here = useCurrentContext();
  const [query, setQuery] = useState(initial);
  const [index, setIndex] = useState(0);
  const [error, setError] = useState<Error | null>(null);
  const [busy, setBusy] = useState(false);
  // A rollback runs on a second Enter, after the footer says what it does.
  const [armed, setArmed] = useState<string | null>(null);

  const help = useHelpSearch(query !== "");
  const operator = useSeesPlatform();
  const rows = useMemo((): Row[] => {
    const matches = matchCommands(commands, query).map((m) => ({
      ...m,
      group: m.command.group,
    }));
    if (query) return [...matches, ...helpRows(help, query, operator)];
    // With nothing typed, the last few commands come first, then places to
    // go, then actions: Enter on an untouched palette never changes anything.
    const recent = recentIds().flatMap((id) => {
      const command = commands.find((c) => c.id === id);
      return command ? [{ command, score: 0, group: "Recent" }] : [];
    });
    const seen = new Set(recent.map((r) => r.command.id));
    const rest = matches.filter((m) => !seen.has(m.command.id));
    return [
      ...recent.filter((r) => r.command.group === "Go to"),
      ...rest.filter((m) => m.group === "Go to"),
      // Recent actions lead the actions, under the same heading.
      ...recent
        .filter((r) => r.command.group !== "Go to")
        .map((r) => ({ ...r, group: r.command.group })),
      ...rest.filter((m) => m.group !== "Go to"),
    ];
  }, [commands, query, help, operator]);
  const selected = rows[Math.min(index, rows.length - 1)];

  // Hand focus back to wherever it was when the palette opened.
  useRestoreFocus();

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
      navigator.clipboard.writeText(selected.command.cli);
    }
  }

  // The native <dialog> traps focus and closes on Escape; the input keeps
  // focus and points at the selected row with aria-activedescendant.
  const optionId = (i: number) => `palette-option-${i}`;
  const selectedIndex = selected ? rows.indexOf(selected) : -1;
  return (
    <Dialog
      title="Command palette"
      bare
      onClose={onClose}
      className="mx-auto mt-24 mb-auto max-w-[min(720px,calc(100vw-2rem))] overflow-hidden shadow-2xl shadow-black/50"
    >
      {/* biome-ignore lint/a11y/noStaticElementInteractions: keys come from the combobox input inside */}
      <div onKeyDown={onKeyDown}>
        <div className="flex items-center gap-2.5 border-b border-line px-4 py-3.5">
          <Icon name="search" className="text-mut" />
          <input
            // The dialog focuses it when it opens.
            data-autofocus
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setIndex(0);
              setArmed(null);
            }}
            placeholder="Search or run"
            aria-label="Search or run"
            role="combobox"
            aria-expanded
            aria-controls="palette-list"
            aria-autocomplete="list"
            aria-activedescendant={
              selectedIndex >= 0 ? optionId(selectedIndex) : undefined
            }
            className="min-w-0 flex-1 bg-transparent text-md outline-none"
          />
          {here.project && (
            <span className="text-xs text-faint">in {here.project}</span>
          )}
        </div>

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
          <span>
            <kbd>↑</kbd> <kbd>↓</kbd> move
          </span>
          <span>
            <kbd>↵</kbd> run
          </span>
          <span>
            <kbd>{modKey.trim()}C</kbd> copy command
          </span>
          <ErrorText error={error} />
          <span className="ml-auto">
            <kbd>esc</kbd> close
          </span>
        </div>
      </div>
    </Dialog>
  );
}

/** A ref callback: scrolls the row into the list's view when it appears. */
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
      // The selected row stays in view as the keys move it.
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

/** Commands that change what runs and can't be taken back quietly. */
const asks = (command: Command) => command.id.startsWith("rollback:");

/** The label with its strong part bold and release numbers in mono. */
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
