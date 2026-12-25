/**
 * A tab's first message: the stream, the events it wants, and after how
 * many ms without a word (pings included) the connection counts as dead.
 */
export type Follow = { url: string; names: readonly string[]; silence: number };

/**
 * What a tab is sent: how the stream is at once (`joined` while it first
 * connects, `ready`, or `down`), then its events. `lost` says the worker
 * gave up on a tab that didn't answer a ping (a closed or frozen one).
 * `pings` says the server sends pings, so a silence means something.
 */
export type Relayed = {
  type: string;
  data?: string;
  readyState: number;
  pings: boolean;
};

/** How long a tab has to answer a ping. */
const ANSWER_TIME = 10_000;

/** Each tab, with when the ping it hasn't answered went out (0: none). */
const tabs = new Map<MessagePort, number>();
const names = new Set(["open", "ready", "ping", "end", "error"]);
let source: EventSource | undefined;
let state: "joined" | "ready" | "down" = "joined";
let pings = false;
let heard = 0;

/**
 * Holds one event stream for every tab that connects, and closes it when
 * the last one leaves. Each worker follows one URL, which is its name:
 * tabs reach it through useEventStream's `shared`.
 */
addEventListener("connect", (event) => {
  if (!(event instanceof MessageEvent)) return;
  const [tab] = event.ports;
  if (!tab) return;
  tab.onmessage = ({ data }: MessageEvent<Follow | "pong" | "close">) => {
    if (data === "close") leave(tab);
    else if (data === "pong") {
      if (tabs.has(tab)) tabs.set(tab, 0);
    } else {
      tabs.set(tab, 0);
      for (const name of data.names) {
        names.add(name);
        source?.addEventListener(name, relay);
      }
      if (pings && Date.now() - heard >= data.silence) stop();
      source ??= follow(data.url);
      send(tab, state);
    }
  };
});

function send(tab: MessagePort, type: string, data?: string) {
  const readyState = source?.readyState ?? EventSource.CLOSED;
  tab.postMessage({ type, data, readyState, pings } satisfies Relayed);
}

function leave(tab: MessagePort) {
  tabs.delete(tab);
  if (tabs.size === 0) stop();
}

function stop() {
  source?.close();
  source = undefined;
  state = "joined";
  pings = false;
}

function follow(url: string) {
  const opened = new EventSource(url, { withCredentials: true });
  heard = Date.now();
  for (const name of names) opened.addEventListener(name, relay);
  return opened;
}

function relay(event: Event) {
  heard = Date.now();
  const data = event instanceof MessageEvent ? event.data : undefined;
  if (event.type === "ready") {
    state = "ready";
    pings = false;
  } else if (event.type === "ping") {
    pings = true;
    for (const [tab, since] of tabs) {
      if (since && heard - since > ANSWER_TIME) {
        send(tab, "lost");
        leave(tab);
      } else tabs.set(tab, since || heard);
    }
  } else if (event.type === "error") state = "down";
  for (const tab of tabs.keys()) send(tab, event.type, data);
  if (
    event.type === "error" &&
    (data !== undefined || source?.readyState === EventSource.CLOSED)
  )
    stop();
}
