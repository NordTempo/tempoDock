import {
  createContext,
  lazy,
  type ReactNode,
  Suspense,
  use,
  useState,
} from "react";
import { CreateHost } from "../features/create/open";
import { DeployHost } from "../features/deploy/start";
import { useRestoreFocus } from "../ui/hooks";
import { ConfirmHost } from "./confirmHost";
import { useKeydown } from "./keys";
import { PaletteFrame } from "./PaletteFrame";

const PaletteContext = createContext<(query?: string) => void>(() => {});

const PaletteDialog = lazy(() => import("./PaletteDialog"));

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

function Palette({
  initial,
  onClose,
}: {
  initial: string;
  onClose: () => void;
}) {
  const [query, setQuery] = useState(initial);
  const typing = { query, onQuery: setQuery, onClose };
  useRestoreFocus();
  return (
    <Suspense
      fallback={
        <PaletteFrame
          {...typing}
          onKeyDown={(e) => e.key === "Enter" && e.preventDefault()}
        />
      }
    >
      <PaletteDialog {...typing} />
    </Suspense>
  );
}
