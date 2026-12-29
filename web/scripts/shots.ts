/**
 * Dock's UI on a seeded fake-runtime daemon (lib/daemon.ts), for agents
 * checking and showing a UI change. Two modes:
 *
 *   --check   each route as text: console errors, exceptions, failed or
 *             5xx requests, accessibility problems (unnamed controls,
 *             names that leave out what a control shows) and layout
 *             problems (a page or table too wide for its place, table
 *             text squeezed; at desktop, 110% zoom and phone width) as
 *             FAIL lines, 4xx as warn lines, and an outline of its
 *             main region; exit 1 on any FAIL
 *   (default) screenshots at desktop and phone width, dark
 *
 * Usage (from the repo root):
 *
 *   node web/scripts/shots.ts --check '/$org/$project/$environment/$service/monitor' /acme/inbox
 *   node web/scripts/shots.ts --check --all
 *   node web/scripts/shots.ts '/$org/$project/$environment/$service/monitor'
 *   node web/scripts/shots.ts --help
 *
 * Routes are paths as in docs/feature-map.md: $org, $project,
 * $environment and $service become the seed's acme, shop, production and
 * web unless --param says otherwise; --all takes every page there, and the
 * org's once more with the seed's longest names. --check uses this worktree's devd
 * (scripts/dev/devd), starting it when it isn't running and leaving it
 * up; screenshots use it when it runs healthy and current, or boot a
 * throwaway daemon that stops with the script.
 */
import { spawnSync } from "node:child_process";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { parseArgs } from "node:util";
import { closeBrowsers, evaluate, Page } from "./lib/browser.ts";
import {
  type AxNode,
  a11y,
  findings,
  misfits,
  outline,
  type PageEvent,
} from "./lib/check.ts";
import {
  boot,
  decide,
  devdDir,
  ensure,
  type Instance,
  killOwned,
  locked,
  observe,
  readInstance,
  repo,
  tempRoot,
  used,
} from "./lib/daemon.ts";

const usage = `node web/scripts/shots.ts [flags] [route ...]

  --check           each route as text instead of images: FAIL lines for
                    console errors, exceptions, failed or 5xx requests
                    and accessibility problems, and for a page or table
                    too wide or table text squeezed (at desktop, 110%
                    zoom and phone width, and beside the Deploys
                    panel); warn lines for 4xx, an outline of the main
                    region, ok when clean; exit 1 on any FAIL. Desktop
                    width unless --only phone. Uses this worktree's devd
                    (starts it if needed; scripts/dev/devd down stops it)
  --all             every page in docs/feature-map.md whose parameters
                    the seed fills, and the org's again in the seed's
                    org of long names (CI's web job runs --check --all)

Without --check: screenshots of each route at desktop (1440x900, or
--width) and phone (390x844) width, dark mode, into --out as <route>.desktop.png and
<route>.phone.png.

  --out DIR         where the images go (default .data/shots; older shots
                    there are removed first)
  --ui dev|built    dev: Vite serves web/src (default); built: the UI in
                    web/dist, embedded at build (run make web first)
  --param k=v       a route parameter: org, project, environment, service
                    (default acme, shop, production, web), site, server,
                    number, topic (shop.example.com, acme-1, 3,
                    deploying); repeatable
  --only desktop|phone   one width
  --width PX        the desktop width (default 1440; 1920 shows how pages
                    use a wide screen)
  --no-seed         an empty Dock (only the first user), always throwaway
  --video           also flow.webm: the routes one after another, desktop
  --hold            keep everything running after the shots, until Ctrl-C
  --wait MS         extra time after a page settles (default 300)
  --run JS          a script run on each page after it settles, before
                    the shot (open a dialog, type a search); it may
                    return a promise

With no route it takes the projects page, a project, a service and its
logs. Needs Go, pnpm install in web/ and a Chrome or Chromium (CHROME,
an installed one, or Playwright's headless shell).`;

const { values: flags, positionals } = parseArgs({
  allowPositionals: true,
  options: {
    check: { type: "boolean", default: false },
    all: { type: "boolean", default: false },
    out: { type: "string", default: join(repo, ".data/shots") },
    ui: { type: "string", default: "dev" },
    param: { type: "string", multiple: true, default: [] },
    only: { type: "string" },
    width: { type: "string", default: "1440" },
    "no-seed": { type: "boolean", default: false },
    video: { type: "boolean", default: false },
    hold: { type: "boolean", default: false },
    wait: { type: "string", default: "300" },
    run: { type: "string" },
    help: { type: "boolean", short: "h", default: false },
  },
});

if (flags.help) {
  console.log(usage);
  process.exit(0);
}

function fail(msg: string): never {
  console.error(`shots: ${msg}`);
  process.exit(1);
}
const log = (s: string) => console.log(`shots: ${s}`);

if (flags.ui !== "dev" && flags.ui !== "built") fail("--ui is dev or built");

const params: Record<string, string> = {
  org: "acme",
  project: "shop",
  environment: "production",
  service: "web",
  site: "shop.example.com",
  server: "acme-1",
  number: "3",
  topic: "deploying",
};
for (const p of flags.param) {
  const [k, v] = p.split("=");
  if (!k || !v) fail(`--param ${p}: want key=value`);
  params[k] = v;
}

function featureMapPages() {
  const md = readFileSync(join(repo, "docs/feature-map.md"), "utf8");
  const pages = md.split("\n## Pages\n")[1]?.split("\n## ")[0];
  if (!pages) fail("docs/feature-map.md has no Pages section");
  return [...pages.matchAll(/^\|[^|\n]*\| `([^`]+)` \|/gm)].flatMap(
    (m) => m[1] ?? [],
  );
}

/** The seed's org whose names are as long as they get (cmd/dock-demo/stress.go). */
const longest: Record<string, string> = {
  ...params,
  org: "international-customer-platforms",
  project: "customer-subscription-management",
  environment: "international-acceptance-testing",
  service: "payment-gateway-webhook-consumer",
  site: "payment-gateway-webhooks.international-acceptance.customer-platforms.example.com",
  number: "2",
};

const fill = (r: string, values = params) =>
  r.replace(/\$(\w+)/g, (m, k: string) => values[k.replace(/_$/, "")] ?? m);
/** Pages --all opens for another service too: web's table there is empty. */
const others = flags.all
  ? ["/$org/$project/$environment/db/settings#backups"]
  : [];
const mapped = flags.all ? featureMapPages() : [];
const pages = [
  ...[...mapped, ...others].map((r) => fill(r)),
  ...mapped
    .filter((r) => r.includes("$org") && !fill(r).includes("$"))
    .map((r) => fill(r, longest)),
];
const unfilled = pages.filter((r) => r.includes("$"));
if (unfilled.length > 0) {
  log(`left out (no seeded value): ${unfilled.join(" ")}`);
}
const routes = [
  ...pages.filter((r) => !r.includes("$")),
  ...(positionals.length > 0 || flags.all
    ? positionals
    : [
        "/$org",
        "/$org/$project",
        "/$org/$project/$environment/$service",
        "/$org/$project/$environment/$service/monitor",
      ]
  ).map((r) => fill(r)),
];

const desktopWidth = Number(flags.width);
if (!Number.isInteger(desktopWidth) || desktopWidth < 640)
  fail("--width is a whole number of pixels, at least 640");
const everyViewport = [
  {
    name: "desktop",
    width: desktopWidth,
    height: desktopWidth > 1440 ? 1080 : 900,
    scale: 1,
    mobile: false,
  },
  { name: "phone", width: 390, height: 844, scale: 2, mobile: true },
];
const viewports = everyViewport.filter((v) =>
  flags.only ? v.name === flags.only : !flags.check || v.name === "desktop",
);
/** Where --check measures widths: every viewport, and the desktop at 110% zoom. */
const measured = (flags.only ? viewports : everyViewport).flatMap((v) =>
  v.mobile ? [v] : [v, { ...v, width: Math.round(v.width / 1.1) }],
);
/**
 * The desktop widths measured once more with the room the Deploys panel
 * takes, and the desktop at 90% zoom, where a table has room between its
 * narrow and its full form.
 */
const besideDeploys = measured.flatMap((v) => {
  if (v.mobile) return [];
  return v.width === desktopWidth
    ? [{ ...v, width: Math.round(v.width / 0.9) }, v]
    : [v];
});
if (viewports.length === 0) fail("--only is desktop or phone");

if (!flags.check) {
  mkdirSync(flags.out, { recursive: true });
  for (const f of readdirSync(flags.out)) {
    if (/\.(desktop|phone)\.png$|^flow\.webm$/.test(f)) {
      rmSync(join(flags.out, f));
    }
  }
}
if (flags.ui === "built" && !existsSync(join(repo, "web/dist/index.html"))) {
  fail("--ui built needs web/dist: run make web first");
}

let throwawayDir = "";
process.on("exit", () => {
  closeBrowsers();
  killOwned();
  if (throwawayDir) rmSync(throwawayDir, { recursive: true, force: true });
});
for (const sig of ["SIGINT", "SIGTERM"] as const) {
  process.on(sig, () => process.exit(130));
}

async function dock(): Promise<Instance> {
  if (flags.check && !flags["no-seed"]) {
    const { instance, how } = await ensure(log);
    if (how !== "reused") {
      log(
        `devd ${how} at ${instance.api}; it stays up (scripts/dev/devd down)`,
      );
    }
    return instance;
  }
  if (!flags["no-seed"] && devdRecorded()) {
    try {
      const seen = await locked(async (dir) => {
        const seen = await observe(dir, log);
        if (decide(seen).action === "reuse") used(dir);
        return seen;
      });
      if (decide(seen).action === "reuse" && seen.instance) {
        return seen.instance;
      }
    } catch (e) {
      log(`not reusing devd: ${e instanceof Error ? e.message : e}`);
    }
  }
  throwawayDir = mkdtempSync(join(tempRoot(), "dock-shots-"));
  log(`starting a throwaway Dock (${throwawayDir})`);
  return boot({
    dir: throwawayDir,
    persistent: false,
    seed: !flags["no-seed"],
    vite: flags.ui === "dev",
    log,
  });
}

function devdRecorded() {
  const dir = devdDir();
  try {
    return !!readInstance(dir);
  } catch (e) {
    log(`not reusing devd: ${e instanceof Error ? e.message : e}`);
    return false;
  }
}

let instance: Instance;
try {
  instance = await dock();
} catch (e) {
  fail(e instanceof Error ? e.message : String(e));
}
const base = flags.ui === "dev" && instance.ui ? instance.ui : instance.api;
const wait = Number(flags.wait);
const firstViewport = viewports[0] ?? fail("no viewport");
const page = await signedIn().catch((e) =>
  fail(e instanceof Error ? e.message : String(e)),
);

if (flags.check) await check(page);
else await shoot(page);

async function signedIn() {
  const page = await Page.launch();
  await page.size(firstViewport);
  await page.signIn(base, instance.email, instance.password);
  return page;
}

/** Checks every route, a few at a time when there are many, and prints them in order. */
async function check(first: Page) {
  const results: ({ lines: string[]; failed: boolean } | undefined)[] = [];
  let next = 0;
  let printed = 0;
  const work = async (page: Page) => {
    for (let i = next++; i < routes.length; i = next++) {
      results[i] = await checkRoute(page, routes[i] ?? "/");
      for (let r = results[printed]; r; r = results[++printed])
        console.log(r.lines.join("\n"));
    }
  };
  const others = Math.min(2, Math.floor(routes.length / 10));
  await Promise.all([
    work(first),
    ...Array.from({ length: others }, async () => {
      const page = await signedIn().catch((e) =>
        log(`one browser fewer: ${e instanceof Error ? e.message : e}`),
      );
      if (page) await work(page);
    }),
  ]);
  const failed = results.filter((r) => r?.failed).length;
  if (failed) console.log(`FAIL: ${failed} of ${routes.length} route(s)`);
  await flushed();
  process.exit(failed ? 1 : 0);
}

/** One route's --check: what to print, and whether it failed. */
async function checkRoute(page: Page, route: string) {
  const lines = [`== ${route}`];
  try {
    await page.size(firstViewport);
    await page.open(base + route, wait);
    const { nodes } = await page.cdp.send<{ nodes: AxNode[] }>(
      "Accessibility.getFullAXTree",
    );
    const missing = await evaluate<boolean>(
      page.cdp,
      '!!document.querySelector("[data-not-found]")',
    );
    const misfit = await layout(page);
    const events: PageEvent[] = [
      ...page.events,
      ...(missing ? [{ kind: "notFound" as const }] : []),
      ...a11y(nodes),
      ...misfit,
    ];
    lines.push(...outline(nodes));
    const found = findings(events, new URL(base).origin);
    lines.push(
      ...found.map(
        (f) => `${f.level === "error" ? "FAIL" : "warn"}: ${f.text}`,
      ),
    );
    const failed = found.some((f) => f.level === "error");
    if (!failed) lines.push(`ok: ${route}`);
    return { lines, failed };
  } catch (e) {
    lines.push(`FAIL: ${e instanceof Error ? e.message : e}`);
    return { lines, failed: true };
  }
}

/**
 * What doesn't fit on the page now open, at each measured width. It gets
 * two frames to lay out again after a resize, and a second look before
 * something counts. Leaves the page at the last width.
 */
async function layout(page: Page): Promise<PageEvent[]> {
  const measure = () =>
    evaluate<string[]>(
      page.cdp,
      `new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))).then(${misfits})`,
    );
  const events: PageEvent[] = [];
  const states = [
    ...measured.map((v) => ({ v, deploys: false })),
    ...besideDeploys.map((v) => ({ v, deploys: true })),
  ];
  for (const { v, deploys } of states) {
    await page.size(v);
    await evaluate(
      page.cdp,
      `document.documentElement.classList.toggle("queue-open", ${deploys})`,
    );
    await sleep(100);
    if ((await measure()).length === 0) continue;
    await sleep(500);
    for (const what of await measure())
      events.push({ kind: "misfit", at: v.width, deploys, what });
  }
  return events;
}

function flushed() {
  return new Promise<void>((done) => process.stdout.write("", () => done()));
}

async function shoot(page: Page) {
  const slug = (route: string) =>
    route.replace(/^\/+|\/+$/g, "").replace(/[^\w.-]+/g, "-") || "index";
  let failed = 0;
  let missing = 0;
  for (const v of viewports) {
    await page.size(v);
    for (const route of routes) {
      try {
        await page.open(base + route, wait);
        if (flags.run) {
          await evaluate(page.cdp, flags.run);
          await sleep(wait);
        }
      } catch (e) {
        console.log(`shots: ${route}: ${e instanceof Error ? e.message : e}`);
        missing++;
        continue;
      }
      const shot = await page.cdp.send<{ data: string }>(
        "Page.captureScreenshot",
        { format: "png" },
      );
      const file = join(flags.out, `${slug(route)}.${v.name}.png`);
      writeFileSync(file, Buffer.from(shot.data, "base64"));
      const problems = findings(page.events, new URL(base).origin).filter(
        (f) => f.level === "error",
      );
      const note = problems.length
        ? `  ${problems.length} error(s): ${problems[0]?.text}`
        : "";
      if (problems.length) failed++;
      console.log(`shots: ${file}${note}`);
    }
  }
  if (flags.video) await record(page);
  if (flags.hold && !missing) {
    const stops = throwawayDir
      ? "Ctrl-C stops it"
      : "it is devd's: Ctrl-C leaves it up, scripts/dev/devd down stops it";
    log(
      `holding ${base} (sign in as ${instance.email} / ${instance.password}); ${stops}`,
    );
    await new Promise(() => {});
  }
  if (failed) log(`${failed} page(s) logged errors (above)`);
  if (missing) log(`${missing} image(s) not taken (above)`);
  await flushed();
  process.exit(missing ? 1 : 0);
}

function ffmpeg() {
  if (process.env.FFMPEG) return process.env.FFMPEG;
  const found = spawnSync("sh", ["-c", "command -v ffmpeg"], {
    encoding: "utf8",
  }).stdout?.trim();
  if (found) return found;
  const cache = join(homedir(), ".cache/ms-playwright");
  const dir = existsSync(cache)
    ? readdirSync(cache)
        .filter((d) => d.startsWith("ffmpeg-"))
        .at(-1)
    : undefined;
  return dir ? join(cache, dir, "ffmpeg-linux") : fail("no ffmpeg; set FFMPEG");
}

async function record(page: Page) {
  const desktop = viewports.find((v) => v.name === "desktop") ?? viewports[0];
  if (desktop) await page.size(desktop);
  const frames: { jpeg: Buffer; at: number }[] = [];
  page.cdp.on("Page.screencastFrame", (p) => {
    frames.push({
      jpeg: Buffer.from(String(p.data), "base64"),
      at: Date.now(),
    });
    void page.cdp.send("Page.screencastFrameAck", { sessionId: p.sessionId });
  });
  await page.cdp.send("Page.startScreencast", { format: "jpeg", quality: 85 });
  for (const route of routes) {
    await page.open(base + route, wait);
    await sleep(1500);
  }
  await page.cdp.send("Page.stopScreencast");
  const end = Date.now();
  const fps = 25;
  const piped = frames.flatMap((f, i) => {
    const ms = (frames[i + 1]?.at ?? end) - f.at;
    return Array<Buffer>(Math.max(1, Math.round((ms * fps) / 1000))).fill(
      f.jpeg,
    );
  });
  const out = join(flags.out, "flow.webm");
  const args = [
    ["-loglevel", "error"],
    ["-f", "image2pipe"],
    ["-c:v", "mjpeg"],
    ["-framerate", String(fps)],
    ["-i", "pipe:0"],
    ["-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2"],
    ["-c:v", "libvpx-vp9"],
    ["-b:v", "1M"],
    ["-deadline", "realtime"],
    ["-cpu-used", "8"],
  ].flat();
  const enc = spawnSync(ffmpeg(), [...args, "-y", out], {
    input: Buffer.concat(piped),
    maxBuffer: 1 << 26,
    encoding: "utf8",
  });
  if (enc.status !== 0) fail(`ffmpeg: ${enc.stderr.slice(-2000)}`);
  console.log(`shots: ${out}`);
}
