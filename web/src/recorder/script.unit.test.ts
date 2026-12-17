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

/** Runs the script on a page that records every load, and says what it did. */
function load(page: {
  webdriver?: boolean;
  driver?: boolean;
  outer?: number;
  headless?: boolean;
  cached?: boolean;
  loading?: boolean;
}) {
  const loaded: string[] = [];
  const beacons: string[] = [];
  const on: Record<string, () => void> = {};
  const document = {
    currentScript: null,
    referrer: "",
    visibilityState: "visible",
    readyState: page.loading ? "loading" : "complete",
    querySelector: () => null,
    addEventListener: (type: string, fn: () => void) => {
      on[type] = fn;
    },
    createElement: () => ({}) as { src?: string },
    head: { appendChild: (el: { src?: string }) => loaded.push(el.src ?? "") },
  };
  const window: Record<string, unknown> = {
    document,
    location: { href: "https://shop.example.com/", host: "shop.example.com" },
    navigator: {
      language: "nb-NO",
      webdriver: page.webdriver ?? false,
      plugins: page.headless ? [] : [{ name: "PDF Viewer" }],
      sendBeacon: (_: string, body: string) => beacons.push(body) > 0,
    },
    screen: { width: 1512, height: 982 },
    history: { pushState: () => {} },
    addEventListener: () => {},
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
  window.window = window;
  // Every page load records (r: 100), as a site sampling all of them.
  runInNewContext(source.replace("/*c*/{}", '{"r":100}'), window);
  return {
    loaded,
    get beacons() {
      return beacons.map((b) => JSON.parse(b));
    },
    on,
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
  const loaded = page.on.DOMContentLoaded;
  assert.ok(loaded);
  loaded();
  assert.equal(page.beacons.length, 1);
});
