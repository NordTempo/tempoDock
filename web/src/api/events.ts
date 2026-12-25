import { useEffect, useEffectEvent } from "react";
import { withOrg } from "./client";
import type { Follow, Relayed } from "./stream.worker";
import StreamWorker from "./stream.worker?sharedworker";

export type StreamOptions = {
  /** Close for good on the server's `end` event (logs, build logs). */
  finite?: boolean;
  /**
   * Over plain HTTP, tabs following the same URL share one connection
   * (SharedSource). For a stream every tab keeps open; its URL names the
   * signed-in user, so nobody joins another's.
   */
  shared?: boolean;
  /** Raise it to open the stream again; its `ready` counts as a reconnect. */
  attempt?: number;
  /** The server is subscribed; true after a connection was lost. */
  onReady?: (reconnected: boolean) => void;
  /** The browser reconnected after a drop; events may have been missed. */
  onReconnect?: () => void;
  /** The connection dropped; the browser is retrying (open streams only). */
  onDrop?: () => void;
  /**
   * A finite stream lost its connection and is about to open again, which
   * replays its backlog: drop what was collected. Without it a lost
   * finite stream just closes.
   */
  onRestart?: () => void;
  /** The stream is over: `end`, a problem event, or a refused connection. */
  onClose?: (error: string | null) => void;
};

// Subscribes to one of the daemon's Server-Sent Events streams while mounted
// (and `url` is set), handing each named event's parsed payload to onEvent.
// Payload types come from the spec, so callers name them:
//
//   useEventStream<LogLine>(url, ["line"], (_, line) => append(line));
//
// The daemon ends a stream with an `end` event, or an `error` event that
// carries a problem document; one it drops as it stops has neither. Finite
// streams close on `end`; the event bus stream lets the browser reconnect. An
// HTTP error response (e.g. 401) closes the stream for good. A finite
// stream with onRestart opens again after a lost connection, backing off
// from 1 s to 30 s, and gives up after RETRIES tries in a row
// (docs/performance.md lists the timer).
export function useEventStream<T>(
  url: string | null,
  names: readonly string[],
  onEvent: (name: string, data: T) => void,
  {
    finite = false,
    shared = false,
    attempt = 0,
    onReady,
    onReconnect,
    onDrop,
    onRestart,
    onClose,
  }: StreamOptions = {},
) {
  const dispatch = useEffectEvent((name: string, raw: string) => {
    const data: T = JSON.parse(raw);
    onEvent(name, data);
  });
  const ready = useEffectEvent((again: boolean) => onReady?.(again));
  const reconnected = useEffectEvent(() => onReconnect?.());
  const dropped = useEffectEvent(() => onDrop?.());
  const restart = useEffectEvent(() => onRestart?.());
  const retries = !!onRestart;
  const closed = useEffectEvent((error: string | null) => onClose?.(error));

  const events = names.join(",");

  useEffect(() => {
    if (!url) return;
    let source: EventSource | SharedSource;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let tries = 0;
    let opened = false;
    let wasReady = attempt > 0;
    const connect = () => {
      source =
        shared && sharing
          ? new SharedSource(withOrg(url), events.split(","))
          : new EventSource(withOrg(url), { withCredentials: true });
      // From a SharedSource only: events may have been missed.
      const gap = ({ type }: Event) => {
        wasReady = true;
        dropped();
        if (type !== "down") connect();
      };
      for (const type of ["down", "lost", "unshared"])
        source.addEventListener(type, gap);
      source.addEventListener("ready", () => {
        tries = 0;
        ready(wasReady);
        wasReady = true;
      });
      source.addEventListener("open", () => {
        if (opened) reconnected();
        opened = true;
      });
      for (const name of events.split(",")) {
        source.addEventListener(name, (event: Event) => {
          if (event instanceof MessageEvent) dispatch(name, event.data);
        });
      }
      source.addEventListener("end", () => {
        if (!finite) return;
        source.close();
        closed(null);
      });
      source.addEventListener("error", (event) => {
        if (event instanceof MessageEvent) {
          source.close();
          closed(problemDetail(event.data));
        } else if (finite && retries && tries < RETRIES) {
          source.close();
          timer = setTimeout(
            () => {
              restart();
              connect();
            },
            Math.min(30_000, 1000 * 2 ** tries++),
          );
        } else if (finite || source.readyState === EventSource.CLOSED) {
          source.close();
          closed("connection lost");
        } else {
          dropped();
        }
      });
    };
    connect();
    return () => {
      clearTimeout(timer);
      source.close();
    };
  }, [url, events, finite, retries, shared, attempt]);
}

const RETRIES = 6;

let sharing =
  typeof SharedWorker !== "undefined" && location.protocol === "http:";

/**
 * How long a tab waits for the worker's first answer. On a slow link many
 * tabs opened at once load before the worker's script does; one that gives
 * up takes a connection the script needs.
 */
const JOIN_TIMEOUT = 30_000;

/** Silence after which a stream that pings (every 25 s) is taken for dead. */
const SILENCE = 60_000;

/**
 * An EventSource whose connection every tab with the same `url` shares: a
 * browser opens only six to a plain-HTTP address, and each tab holding one
 * left none to load the seventh. A shared worker holds the stream
 * (stream.worker.ts), so hidden tabs stay live, and it needs no HTTPS.
 *
 * It has three events of its own. `down`: the stream it joined is
 * reconnecting. `lost`: nothing came for SILENCE, because the connection
 * or the tab whose process ran the worker died; open another, which starts
 * the stream again. `unshared`: the worker didn't load, use an
 * EventSource. Chrome tells only one of the tabs waiting for a worker
 * that it failed, so that one tells the others.
 */
class SharedSource extends EventTarget {
  readyState: number = EventSource.CONNECTING;
  readonly #worker: SharedWorker;
  readonly #waiting: BroadcastChannel;
  #timer: ReturnType<typeof setTimeout>;

  constructor(url: string, names: readonly string[]) {
    super();
    const over = (type: "lost" | "unshared") => {
      this.close();
      this.dispatchEvent(new Event(type));
    };
    const failed = () => {
      sharing = false;
      over("unshared");
    };
    this.#timer = setTimeout(failed, JOIN_TIMEOUT);
    this.#waiting = new BroadcastChannel(url);
    this.#waiting.onmessage = failed;
    this.#worker = new StreamWorker({ name: url });
    this.#worker.onerror = () => {
      this.#waiting.postMessage("failed");
      failed();
    };
    this.#worker.port.onmessage = ({ data: event }: MessageEvent<Relayed>) => {
      clearTimeout(this.#timer);
      this.#waiting.close();
      this.#worker.onerror = null;
      if (event.type === "lost") return over("lost");
      if (event.type === "ping") this.#worker.port.postMessage("pong");
      if (event.pings) this.#timer = setTimeout(over, SILENCE, "lost");
      this.readyState = event.readyState;
      this.dispatchEvent(
        event.data === undefined
          ? new Event(event.type)
          : new MessageEvent(event.type, { data: event.data }),
      );
    };
    this.#worker.port.postMessage({
      url,
      names,
      silence: SILENCE,
    } satisfies Follow);
  }

  close() {
    clearTimeout(this.#timer);
    this.#waiting.close();
    this.#worker.onerror = null;
    this.readyState = EventSource.CLOSED;
    this.#worker.port.postMessage("close");
    this.#worker.port.close();
  }
}

function problemDetail(raw: unknown) {
  try {
    const problem: unknown = typeof raw === "string" ? JSON.parse(raw) : null;
    if (typeof problem === "object" && problem && "detail" in problem) {
      return String(problem.detail);
    }
  } catch {}
  return "stream failed";
}
