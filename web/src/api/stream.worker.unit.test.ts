import assert from "node:assert/strict";
import { afterEach, mock, test } from "node:test";
import type { Follow, Relayed } from "./stream.worker.ts";

class FakeSource extends EventTarget {
  static readonly CLOSED = 2;
  static opened: FakeSource[] = [];
  readyState = 1;
  readonly url: string;
  constructor(url: string) {
    super();
    this.url = url;
    FakeSource.opened.push(this);
  }
  close() {
    this.readyState = FakeSource.CLOSED;
  }
  says(type: string, data = "{}") {
    this.dispatchEvent(new MessageEvent(type, { data }));
  }
}

let connect: (event: Event) => void = () => {};
Object.assign(globalThis, {
  EventSource: FakeSource,
  addEventListener: (_: string, on: typeof connect) => {
    connect = on;
  },
});
await import("./stream.worker.ts");

mock.timers.enable({ apis: ["Date"] });

const SILENCE = 60_000;
let inFlight = 0;

/** Counts what a port posts until the other end has handled it. */
function track(port: MessagePort, other: MessagePort) {
  const post = port.postMessage.bind(port);
  port.postMessage = (message: unknown) => {
    inFlight++;
    post(message);
  };
  other.addEventListener("message", () => inFlight--);
}

/** Waits until every message, either way, has been handled. */
async function soon() {
  const start = performance.now();
  while (inFlight > 0) {
    assert(
      performance.now() - start < 5000,
      `${inFlight} messages undelivered`,
    );
    await new Promise((done) => setImmediate(done));
  }
}

const open: MessagePort[] = [];

/** A tab that joined, with the event types it has heard. */
async function join({ names = ["release"], answers = true } = {}) {
  const { port1, port2 } = new MessageChannel();
  const heard: string[] = [];
  port1.onmessage = ({ data }: MessageEvent<Relayed>) => {
    heard.push(data.type);
    if (data.type === "ping" && answers) port1.postMessage("pong");
  };
  connect(new MessageEvent("connect", { ports: [port2] }));
  track(port1, port2);
  track(port2, port1);
  const follow: Follow = { url: "/api/v1/events", names, silence: SILENCE };
  port1.postMessage(follow);
  open.push(port1);
  await soon();
  return { heard, port: port1 };
}

const stream = () => {
  const last = FakeSource.opened.at(-1);
  assert(last);
  return last;
};

afterEach(async () => {
  const ports = open.splice(0);
  for (const port of ports) port.postMessage("close");
  await soon();
  for (const port of ports) port.close();
  FakeSource.opened = [];
});

test("tabs share one stream, and one joining late is told it is ready", async () => {
  const first = await join();
  stream().says("ready");
  const late = await join();
  stream().says("release");
  await soon();
  assert.equal(FakeSource.opened.length, 1);
  assert.deepEqual(first.heard, ["joined", "ready", "release"]);
  assert.deepEqual(late.heard, ["ready", "release"]);
});

test("a tab joining while the stream is down is told so", async () => {
  await join();
  stream().says("ready");
  stream().readyState = 0;
  stream().dispatchEvent(new Event("error"));
  const late = await join();
  stream().says("ready");
  await soon();
  assert.deepEqual(late.heard, ["down", "ready"]);
});

test("a tab of a newer UI gets the events only it asks for", async () => {
  await join();
  const newer = await join({ names: ["release", "newer"] });
  stream().says("newer");
  await soon();
  assert.deepEqual(newer.heard, ["joined", "newer"]);
});

test("the stream outlives the tab that opened it and ends with the last", async () => {
  const first = await join();
  const second = await join();
  first.port.postMessage("close");
  await soon();
  assert.notEqual(stream().readyState, FakeSource.CLOSED);
  second.port.postMessage("close");
  await soon();
  assert.equal(stream().readyState, FakeSource.CLOSED);
});

test("a tab that stops answering pings is let go, and the stream with the last", async () => {
  const gone = await join({ answers: false });
  const here = await join();
  stream().says("ping");
  await soon();
  mock.timers.tick(100);
  stream().says("ping");
  await soon();
  assert.equal(gone.heard.at(-1), "ping", "pings close together prove nothing");
  mock.timers.tick(25_000);
  stream().says("ping");
  await soon();
  assert.equal(gone.heard.at(-1), "lost");
  assert.equal(here.heard.at(-1), "ping");
  assert.notEqual(stream().readyState, FakeSource.CLOSED);
});

test("joining after a silence opens the stream again, once, for every tab", async () => {
  const first = await join();
  stream().says("ready");
  stream().says("ping");
  mock.timers.tick(SILENCE);
  await join();
  await join();
  assert.equal(FakeSource.opened.length, 2);
  assert.equal(FakeSource.opened[0]?.readyState, FakeSource.CLOSED);
  stream().says("ready");
  await soon();
  assert.deepEqual(first.heard, ["joined", "ready", "ping", "ready"]);
});

test("without pings a silence means nothing", async () => {
  await join();
  stream().says("ready");
  mock.timers.tick(10 * SILENCE);
  await join();
  assert.equal(FakeSource.opened.length, 1);
});

test("after a refused stream the next tab opens a new one", async () => {
  const first = await join();
  stream().says("error");
  await soon();
  assert.deepEqual(first.heard, ["joined", "error"]);
  assert.equal(stream().readyState, FakeSource.CLOSED);
  await join();
  assert.equal(FakeSource.opened.length, 2);
});

test("a refused connection (401, 409) carries no data and ends the stream too", async () => {
  await join();
  stream().close();
  stream().dispatchEvent(new Event("error"));
  await soon();
  const next = await join();
  assert.equal(FakeSource.opened.length, 2);
  assert.deepEqual(next.heard, ["joined"]);
});
