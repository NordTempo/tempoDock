import type { KeyboardEvent, ReactNode } from "react";
import { Dialog } from "../ui/Dialog";
import { Icon } from "../ui/icons";
import { useCurrentContext } from "./location";

/**
 * The command palette's window and search field. Alone it is the palette
 * while its results load; `active` is the selected result's id.
 */
export function PaletteFrame({
  query,
  onQuery,
  active,
  onKeyDown,
  onClose,
  children,
}: {
  query: string;
  onQuery: (query: string) => void;
  active?: string;
  onKeyDown?: (event: KeyboardEvent) => void;
  onClose: () => void;
  children?: ReactNode;
}) {
  const here = useCurrentContext();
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
            data-autofocus
            value={query}
            onChange={(e) => onQuery(e.target.value)}
            placeholder="Search or run"
            aria-label="Search or run"
            role="combobox"
            aria-expanded={children !== undefined}
            aria-controls="palette-list"
            aria-autocomplete="list"
            aria-activedescendant={active}
            className="min-w-0 flex-1 bg-transparent text-md outline-none"
          />
          {here.project && (
            <span className="text-xs text-faint">in {here.project}</span>
          )}
        </div>
        {children}
      </div>
    </Dialog>
  );
}
