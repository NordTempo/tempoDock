import { lazy, Suspense, useMemo, useState, useSyncExternalStore } from "react";
import { onLeaveOrg } from "../../data/orgVisit";
import type { ServiceRef } from "../../data/types";
import { useEventListener } from "../../ui/hooks";

// What the shell needs to start a deploy: opening the Deploy window from
// anywhere (the service header, the palette, a release page), reading a
// drop, and the drop target. The window itself and the packer load only
// when it opens.

export type DeployMode = "folder" | "image" | "git";

/** Something dropped onto the service: a folder, or an archive file. */
export type Dropped = { folder: FileSystemDirectoryEntry } | { file: File };

/** How the Deploy window opens: on a mode, or with what was dropped. */
export type DeployStart = { mode?: DeployMode; dropped?: Dropped };

const Window = lazy(() => import("./DeployDialog"));

type Open = { serviceRef: ServiceRef; start: DeployStart; n: number };

let current: Open | null = null;
let opened = 0;
const listeners = new Set<() => void>();

function set(next: Open | null) {
  current = next;
  for (const listener of listeners) listener();
}
onLeaveOrg(() => set(null));

/** Opens the Deploy window for a service; each call opens a fresh one. */
export const openDeploy = (serviceRef: ServiceRef, start: DeployStart = {}) =>
  set({ serviceRef, start, n: ++opened });

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

/** Renders the open Deploy window, loaded on first open. The shell mounts it once. */
export function DeployHost() {
  const open = useSyncExternalStore(subscribe, () => current);
  if (!open) return null;
  return (
    <Suspense fallback={null}>
      <Window
        key={open.n}
        serviceRef={open.serviceRef}
        start={open.start}
        onClose={() => set(null)}
      />
    </Suspense>
  );
}

const isDirectory = (e: FileSystemEntry): e is FileSystemDirectoryEntry =>
  e.isDirectory;

function readDrop(data: DataTransfer): Dropped | null {
  const item = data.items[0];
  const entry = item?.webkitGetAsEntry();
  if (entry && isDirectory(entry)) return { folder: entry };
  const file = data.files[0];
  return file ? { file } : null;
}

/**
 * Takes a folder or an archive dropped anywhere on the page while
 * mounted (and enabled), except on an element that takes the drop itself
 * (its dragover and drop handlers call preventDefault). Returns whether
 * files are being dragged over it.
 */
export function useDropTarget(
  enabled: boolean,
  onDrop: (dropped: Dropped) => void,
) {
  const [over, setOver] = useState(false);
  const depth = useMemo(() => ({ current: 0 }), [enabled]);
  const files = (e: DragEvent) =>
    e.dataTransfer?.types.includes("Files") ?? false;
  const on = { enabled };
  useEventListener(
    window,
    "dragenter",
    (e) => {
      if (!files(e)) return;
      e.preventDefault();
      depth.current++;
      setOver(true);
    },
    on,
  );
  useEventListener(
    window,
    "dragover",
    (e) => {
      if (!files(e) || !e.dataTransfer) return;
      if (e.defaultPrevented) {
        setOver(false);
        return;
      }
      e.preventDefault();
      e.dataTransfer.dropEffect = "copy";
    },
    on,
  );
  useEventListener(
    window,
    "dragleave",
    (e) => {
      if (!files(e)) return;
      depth.current = Math.max(0, depth.current - 1);
      if (depth.current === 0) setOver(false);
    },
    on,
  );
  useEventListener(
    window,
    "drop",
    (e) => {
      if (!files(e) || !e.dataTransfer) return;
      depth.current = 0;
      setOver(false);
      if (e.defaultPrevented) return;
      e.preventDefault();
      const dropped = readDrop(e.dataTransfer);
      if (dropped) onDrop(dropped);
    },
    on,
  );
  if (!enabled && over) setOver(false);
  return enabled && over;
}

/** Shown over the page while a folder is dragged over it. */
export function DropOverlay({ service }: { service: string }) {
  return (
    <div
      aria-hidden
      className="pointer-events-none fixed inset-0 z-30 grid place-items-center border-2 border-dashed border-info bg-page/80"
    >
      <p className="text-md">
        Drop a folder or a .tar.gz to deploy{" "}
        <b className="font-mono font-medium">{service}</b>
      </p>
    </div>
  );
}
