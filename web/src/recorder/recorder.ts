import { record } from "@rrweb/record";
import { recordOptions, scrubber } from "./privacy";

// Dock Analytics' session recorder (ADR 0037, phase A3), served by every
// consent (ADR 0085). dock.consent(false) then sets off and calls stop:

type Config = { m?: number; off?: number; stop?: () => void };

const w = window as Window & { dock?: { r?: Config } };
const config = w.dock?.r ?? {};
const segment = Array.from(crypto.getRandomValues(new Uint8Array(8)), (b) =>
  b.toString(16).padStart(2, "0"),
).join("");

const maxChunk = 384 << 10;
const maxBytes = 8 << 20;
const every = 5000;
const maxEvents = 1000;

let events: { timestamp: number }[] = [];
let seq = 0;
let sent = 0;

function gzip(s: string): Promise<Blob> {
  return new Response(
    new Blob([s]).stream().pipeThrough(new CompressionStream("gzip")),
  ).blob();
}

async function flush(hidden: boolean) {
  const chunk = events;
  if (chunk.length === 0 || sent > maxBytes || config.off) return;
  events = [];
  const first = chunk[0]?.timestamp ?? 0;
  const last = chunk[chunk.length - 1]?.timestamp ?? first;
  const q = new URLSearchParams({
    g: segment,
    q: String(seq++),
    a: String(first),
    b: String(last),
    c: String(Date.now()),
    n: String(chunk.length),
    u: location.origin + location.pathname,
  });
  const body = await gzip(JSON.stringify(chunk));
  sent += body.size;
  if (body.size > maxChunk || sent > maxBytes) {
    stop?.();
    return;
  }
  fetch(`/_dock/a/r?${q}`, {
    method: "POST",
    body,
    keepalive: hidden && body.size < 60000,
  }).catch(() => {});
}

const scrub = scrubber();
const stop = config.off
  ? undefined
  : record({
      emit(e) {
        scrub(e);
        events.push(e);
        if (events.length >= maxEvents) void flush(false);
      },
      ...recordOptions(!!config.m),
    });

const timer = setInterval(() => void flush(false), every);
config.stop = () => {
  stop?.();
  clearInterval(timer);
  events = [];
};
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "hidden") void flush(true);
});
addEventListener("pagehide", () => {
  clearInterval(timer);
  void flush(true);
});
