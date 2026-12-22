import { useQuery } from "@tanstack/react-query";
import { lazy, Suspense, useSyncExternalStore } from "react";
import { Icon } from "../../ui/icons";
import { closeHelp, helpOpen, subscribeHelp } from "../help/open";
import { queueQuery } from "./data";
import { queueCount } from "./queue";

let open = false;
const listeners = new Set<() => void>();

function set(next: boolean) {
  open = next;
  document.documentElement.classList.toggle("queue-open", next);
  for (const listener of listeners) listener();
}

subscribeHelp(() => {
  if (open && helpOpen()) set(false);
});

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

/** Opens the queue's panel, closing help's. */
export const openQueue = () => {
  closeHelp();
  set(true);
};

export const closeQueue = () => set(false);

/** Whether the queue's panel is open. */
export const useQueueOpen = () => useSyncExternalStore(subscribe, () => open);

const QueuePanel = lazy(() => import("./QueuePanel"));

/**
 * Mounts the queue's panel while open, the org's or (in the console)
 * every org's. Help opening closes it. The shell mounts it once.
 */
export function QueueHost({ console }: { console: boolean }) {
  const shown = useQueueOpen();
  if (!shown) return null;
  return (
    <Suspense fallback={null}>
      <QueuePanel console={console} />
    </Suspense>
  );
}

/** "2 deploying · 3 waiting", or "" while nothing is. */
export function countText(active: number, waiting: number) {
  return [
    active > 0 && `${active} deploying`,
    waiting > 0 && `${waiting} waiting`,
  ]
    .filter(Boolean)
    .join(" · ");
}

/**
 * The count of the org's releases deploying and waiting, in the top bar
 * or as a `row` of the side menu: shown only while there are some, and it
 * opens the panel. The queue is read
 * once and kept live by events (data.ts), so the count never polls.
 */
export function DeployCount({ row }: { row?: boolean }) {
  const { data } = useQuery(queueQuery(false));
  const shown = useQueueOpen();
  const { active, waiting } = queueCount(data);
  if (active + waiting === 0) return null;
  return (
    <button
      type="button"
      aria-expanded={shown}
      title="What deploys and what waits for a builder"
      onClick={() => (shown ? closeQueue() : openQueue())}
      className={`aria-expanded:bg-sel aria-expanded:text-fg ${row ? "nav-row" : "flex min-h-[28px] items-center gap-2 rounded-ctl border border-line px-2.5 text-sec hover:border-edge hover:text-fg"}`}
    >
      <span
        aria-hidden
        className={`size-[7px] rounded-full bg-warn ${row ? "mx-1" : ""}`}
      />
      <span className="hidden sm:inline">{countText(active, waiting)}</span>
      <span className="sm:hidden">
        {active + waiting}
        <span className="sr-only"> deploying or waiting</span>
      </span>
    </button>
  );
}

/**
 * The console sidebar's row for every org's queue: its count, and it
 * opens the panel there. The console has no top bar, so the row stands
 * where its other pages are listed.
 */
export function ConsoleDeploys({ className }: { className: string }) {
  const { data } = useQuery(queueQuery(true));
  const shown = useQueueOpen();
  const { active, waiting } = queueCount(data);
  return (
    <button
      type="button"
      aria-expanded={shown}
      onClick={() => (shown ? closeQueue() : openQueue())}
      className={className}
    >
      <Icon name="list" className="text-mut" />
      <span className="flex-1 text-left">Deploys</span>
      {active + waiting > 0 && (
        <span className="text-2xs text-warn">
          {active}
          {waiting > 0 && ` · ${waiting}`}
          <span className="sr-only"> deploying or waiting</span>
        </span>
      )}
    </button>
  );
}
