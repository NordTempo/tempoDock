// The analytics script (internal/analytics/ingest/s.js) run against a stub
// page, for what only the browser side decides: an automated page loads
// no session recorder, and a beacon carries the page's automation signs.
// Run by `pnpm check:unit` (node --test).
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";
import { runInNewContext } from "node:vm";

const source = readFileSync(
  join(import.meta.dirname, "../../../internal/analytics/ingest/s.js"),
  "utf8",
);

const errorsSource = readFileSync(
  join(import.meta.dirname, "../../../internal/analytics/ingest/ev.js"),
  "utf8",
);

/** Runs the script on a page that records every load, and says what it did. */
function load(page: {
  webdriver?: boolean;
  driver?: boolean;
  outer?: number;
  headless?: boolean;
  cached?: boolean;
  loading?: boolean;
  /** Leaves the page alone: no press, no pointer moving. */
  idle?: boolean;
  /** The site collects errors and Web Vitals: ev.js is spliced in. */
  errors?: boolean;
  /** Everything waits for consent, which the page gave before the script. */
  consentAll?: boolean;
  /** navigator.languages is empty. */
  noLanguages?: boolean;
  /** A Chrome user agent in a browser without navigator.userAgentData. */
  spoofed?: boolean;
  /** Framed by a plain-HTTP page: not a secure context. */
  insecure?: boolean;
  /** What WebGL says renders it. */
  renderer?: string;
}) {
  let contexts = 0;
  let released = 0;
  const loaded: string[] = [];
  const beacons: string[] = [];
  const on: Record<string, (() => void)[]> = {};
  const onWindow: Record<string, (ev: { isTrusted: boolean }) => void> = {};
  let timer: (() => void) | undefined;
  const document = {
    currentScript: null,
    referrer: "",
    visibilityState: "visible",
    readyState: page.loading ? "loading" : "complete",
    querySelector: () => null,
    addEventListener: (type: string, fn: () => void) => {
      on[type] = [...(on[type] ?? []), fn];
    },
    createElement: (tag: string) =>
      tag === "canvas"
        ? {
            getContext: () => {
              contexts++;
              return {
                RENDERER: 7937,
                getExtension: (name: string) =>
                  name === "WEBGL_lose_context"
                    ? { loseContext: () => released++ }
                    : null,
                getParameter: () =>
                  page.renderer ??
                  "ANGLE (Apple, ANGLE Metal Renderer: Apple M2, Unspecified Version)",
              };
            },
          }
        : ({} as { src?: string }),
    head: { appendChild: (el: { src?: string }) => loaded.push(el.src ?? "") },
  };
  const window: Record<string, unknown> = {
    document,
    location: { href: "https://shop.example.com/", host: "shop.example.com" },
    navigator: {
      language: "nb-NO",
      webdriver: page.webdriver ?? false,
      plugins: page.headless ? [] : [{ name: "PDF Viewer" }],
      languages: page.noLanguages ? [] : ["nb-NO", "en"],
      userAgentData: page.spoofed ? undefined : { mobile: false },
      sendBeacon: (_: string, body: string) => beacons.push(body) > 0,
    },
    screen: { width: 1512, height: 982 },
    history: { pushState: () => {} },
    addEventListener: (
      type: string,
      fn: (ev: { isTrusted: boolean }) => void,
    ) => {
      onWindow[type] = fn;
    },
    setTimeout: (fn: () => void) => {
      timer = fn;
    },
    clearTimeout: () => {
      timer = undefined;
    },
    isSecureContext: !page.insecure,
    CompressionStream: class {},
    chrome: page.headless ? undefined : {},
    outerWidth: page.outer ?? 1512,
    outerHeight: page.outer ?? 982,
    performance: {
      getEntriesByType: () => [
        {
          responseStart: 40,
          transferSize: page.cached ? 0 : 3400,
          workerStart: 0,
        },
      ],
    },
    JSON,
    Math: Object.assign(Object.create(Math), { random: () => 0 }),
    String,
  };
  if (page.driver) window.__playwright__binding__ = {};
  if (page.consentAll) window.dock = { consent: true };
  window.window = window;
  // Every page load records (r: 100), as a site sampling all of them.
  const script = page.errors ? source.replace("/*ev*/", errorsSource) : source;
  const config = page.consentAll ? '{"r":100,"c":2}' : '{"r":100}';
  runInNewContext(script.replace("/*c*/{}", config), window);
  if (!page.idle) onWindow.pointerdown?.({ isTrusted: true });
  return {
    loaded,
    get beacons() {
      return beacons.map((b) => JSON.parse(b));
    },
    on,
    onWindow,
    withdraw: () =>
      (window.dock as { consent: (yes: boolean) => void }).consent(false),
    track: (name: string) =>
      (window.dock as { track: (n: string) => void }).track(name),
    get contexts() {
      return contexts;
    },
    get released() {
      return released;
    },
    /** Runs out the wait for the visitor. */
    wait: () => timer?.(),
    hide: () => {
      document.visibilityState = "hidden";
      for (const fn of on.visibilitychange ?? []) fn();
    },
  };
}

test("a sampled page with consent loads the recorder", () => {
  const { loaded, beacons } = load({});
  assert.deepEqual(loaded, ["/_dock/a/r.js"]);
  assert.equal(beacons[0].a, undefined);
});

test("an automated page loads no recorder and says why", () => {
  for (const [page, sign] of [
    [{ webdriver: true }, 1],
    [{ driver: true }, 2],
  ] as const) {
    const { loaded, beacons } = load(page);
    assert.deepEqual(loaded, [], JSON.stringify(page));
    assert.equal(beacons[0].a, sign);
  }
});

test("a page without an outer window is a sign, not a reason to stop", () => {
  const { loaded, beacons } = load({ outer: 0 });
  assert.deepEqual(loaded, ["/_dock/a/r.js"]);
  assert.equal(beacons[0].a, 4);
});

test("a Chrome without its own globals or plugins says so", () => {
  const { loaded, beacons } = load({ headless: true });
  assert.deepEqual(loaded, ["/_dock/a/r.js"]);
  assert.equal(beacons[0].a, 8 | 16);
});

test("a page from the browser's cache says so", () => {
  assert.equal(load({ cached: true }).beacons[0].c, 1);
  assert.equal(load({}).beacons[0].c, undefined);
});

test("a page still streaming sends its page view once it is all there", () => {
  const page = load({ loading: true });
  assert.equal(page.beacons.length, 0);
  const loaded = page.on.DOMContentLoaded?.[0];
  assert.ok(loaded);
  loaded();
  assert.equal(page.beacons.length, 1);
});

test("a page view waits for the visitor and says whether they engaged", () => {
  const pressed = load({ idle: true });
  assert.equal(pressed.beacons.length, 0);
  pressed.onWindow.pointerdown?.({ isTrusted: false });
  assert.equal(pressed.beacons.length, 0, "a page's own events are no visitor");
  pressed.onWindow.pointerdown?.({ isTrusted: true });
  assert.equal(pressed.beacons[0].g, 1);

  const reading = load({ idle: true });
  reading.wait();
  assert.equal(reading.beacons[0].g, 1, "5 s visible is engaged");

  const bounced = load({ idle: true });
  bounced.hide();
  assert.equal(bounced.beacons[0].g, 0);
});

test("with errors and vitals, a held page view still goes when the page is hidden", () => {
  const page = load({ idle: true, errors: true });
  page.hide();
  assert.equal(page.beacons[0].k, 1);
  assert.equal(page.beacons[0].g, 0);
});

test("a held page view is dropped when consent is withdrawn", () => {
  const page = load({ idle: true, consentAll: true });
  page.withdraw();
  page.hide();
  assert.equal(page.beacons.length, 0);
});

test("an empty navigator.languages and a missing userAgentData are signs", () => {
  assert.equal(load({ noLanguages: true }).beacons[0].a, 64);
  assert.equal(load({ spoofed: true }).beacons[0].a, 128);
  assert.equal(
    load({ spoofed: true, insecure: true }).beacons[0].a,
    undefined,
    "Chrome gives userAgentData only to a secure context",
  );
});

test("WebGL in software is a sign, asked once and only of a visitor who never engaged", () => {
  const engaged = load({
    renderer:
      "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero)), SwiftShader driver)",
  });
  assert.equal(engaged.beacons[0].a, undefined);
  assert.equal(engaged.contexts, 0);

  const headless = load({
    idle: true,
    renderer: "llvmpipe (LLVM 15.0.7, 256 bits)",
  });
  headless.track("signup");
  assert.equal(headless.contexts, 0);
  headless.hide();
  assert.deepEqual(
    headless.beacons.map((b) => b.a),
    [32, 32],
  );
  assert.equal(headless.contexts, 1);
  assert.equal(headless.released, 1, "the context is let go");
  headless.track("after");
  assert.equal(headless.beacons[2].a, 32, "later beacons carry the answer");
  assert.equal(headless.contexts, 1);

  const loading = load({ idle: true, loading: true });
  loading.track("early");
  assert.equal(loading.contexts, 0, "not while the page loads");

  const gpu = load({ idle: true });
  gpu.hide();
  assert.equal(gpu.beacons[0].a, undefined);
});
