/**
 * Dock's UI on a seeded fake-runtime daemon (lib/daemon.ts), for agents
 * checking and showing a UI change. Two modes:
 *
 *   --check   each route as text: console errors, exceptions, failed or
 *             5xx requests and accessibility problems (unnamed
 *             controls, names that leave out what a control shows) as
 *             FAIL lines, 4xx as warn lines, and an outline of its
 *             main region; exit 1 on any FAIL
 *   (default) screenshots at desktop and phone width, dark
 *
 * Usage (from the repo root):
 *
 *   node web/scripts/shots.ts --check '/$org/$project/$environment/$service/logs' /acme/inbox
 *   node web/scripts/shots.ts --check --all
 *   node web/scripts/shots.ts '/$org/$project/$environment/$service/logs'
 *   node web/scripts/shots.ts --help
 *
 * Routes are paths as in docs/feature-map.md: $org, $project,
 * $environment and $service become the seed's acme, shop, production and
 * web unless --param says otherwise; --all takes every page there. --check uses this worktree's devd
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
} from "./lib/daemon.ts";

const usage = `node web/scripts/shots.ts [flags] [route ...]

  --check           each route as text instead of images: FAIL lines for
                    console errors, exceptions, failed or 5xx requests
                    and accessibility problems, warn lines for 4xx, an
                    outline of the main region, ok when clean; exit 1 on any FAIL. Desktop
                    width unless --only phone. Uses this worktree's devd
                    (starts it if needed; scripts/dev/devd down stops it)
  --all             every page in docs/feature-map.md whose parameters
                    the seed fills (CI's web job runs --check --all)

Without --check: screenshots of each route at desktop (1440x900) and
phone (390x844) width, dark mode, into --out as <route>.desktop.png and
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
  --no-seed         an empty Dock (only the first user), always throwaway
  --video           also flow.webm: the routes one after another, desktop
  --hold            keep everything running after the shots, until Ctrl-C
  --wait MS         extra time after a page settles (default 300)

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
    "no-seed": { type: "boolean", default: false },
    video: { type: "boolean", default: false },
    hold: { type: "boolean", default: false },
    wait: { type: "string", default: "300" },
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
  // The seed's, for the pages under one of them.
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

/** The routes of docs/feature-map.md's Pages table, for --all. */
function featureMapPages() {
  const md = readFileSync(join(repo, "docs/feature-map.md"), "utf8");
  const pages = md.split("\n## Pages\n")[1]?.split("\n## ")[0];
  if (!pages) fail("docs/feature-map.md has no Pages section");
  return [...pages.matchAll(/^\|[^|\n]*\| `([^`]+)` \|/gm)].flatMap(
    (m) => m[1] ?? [],
  );
}

const filled = (
  flags.all
    ? [...featureMapPages(), ...positionals]
    : positionals.length > 0
      ? positionals
      : [
          "/$org",
          "/$org/$project",
          "/$org/$project/$environment/$service",
          "/$org/$project/$environment/$service/logs",
        ]
).map((r) =>
  r.replace(/\$(\w+)/g, (m, k: string) => params[k.replace(/_$/, "")] ?? m),
);
// --all leaves out pages that need a parameter the seed has no value for
// (a trace, an image); a route given by hand goes as is.
const unfilled = flags.all ? filled.filter((r) => r.includes("$")) : [];
const routes = filled.filter((r) => !unfilled.includes(r));
if (unfilled.length > 0) {
  log(`left out (no seeded value): ${unfilled.join(" ")}`);
}

const viewports = [
  { name: "desktop", width: 1440, height: 900, scale: 1, mobile: false },
  { name: "phone", width: 390, height: 844, scale: 2, mobile: true },
].filter((v) =>
  flags.only ? v.name === flags.only : !flags.check || v.name === "desktop",
);
if (viewports.length === 0) fail("--only is desktop or phone");

// Older shots go first, so a run that fails early leaves none behind.
// Only this script's own files: --out may be any directory.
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

// Exits stop Chrome and what this script started and still owns; once
// exiting, nothing else runs.
let page: Page | undefined;
let throwawayDir = "";
process.on("exit", () => {
  closeBrowsers();
  killOwned();
  if (throwawayDir) rmSync(throwawayDir, { recursive: true, force: true });
});
for (const sig of ["SIGINT", "SIGTERM"] as const) {
  process.on(sig, () => process.exit(130));
}

/**
 * The Dock to look at: for --check devd (started or replaced as needed);
 * for screenshots devd when it runs healthy and current, else a
 * throwaway one that stops with this script, leaving devd alone.
 */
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
    // Only a probe: whatever stops it (a stuck lock, say) leaves devd as
    // is and these shots on their own Dock.
    try {
      const seen = await locked(() => observe(devdDir(), log));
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

/** Whether devd records an instance; an unreadable record (devd up and
 * down refuse it) isn't one to reuse, so screenshots go throwaway. */
function devdRecorded() {
  // Outside the try: a devd dir that isn't ours must still stop us.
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
  page = await Page.launch();
} catch (e) {
  fail(e instanceof Error ? e.message : String(e));
}
// The built UI is the one the daemon embeds.
const base = flags.ui === "dev" && instance.ui ? instance.ui : instance.api;
const wait = Number(flags.wait);
await page.size(viewports[0] ?? fail("no viewport"));
await page.signIn(base, instance.email, instance.password);

if (flags.check) await check(page);
else await shoot(page);

/** --check: each route's findings and outline as text. */
async function check(page: Page) {
  let failed = 0;
  for (const route of routes) {
    let nodes: AxNode[];
    let missing: boolean;
    try {
      await page.open(base + route, wait);
      ({ nodes } = await page.cdp.send<{ nodes: AxNode[] }>(
        "Accessibility.getFullAXTree",
      ));
      // The app's Not found page in place of the route's logs nothing else.
      missing = await evaluate<boolean>(
        page.cdp,
        '!!document.querySelector("[data-not-found]")',
      );
    } catch (e) {
      // One route that can't be looked at fails alone; the rest still run.
      console.log(`== ${route}`);
      console.log(`FAIL: ${e instanceof Error ? e.message : e}`);
      failed++;
      continue;
    }
    const events: PageEvent[] = [
      ...page.events,
      ...(missing ? [{ kind: "notFound" as const }] : []),
      ...a11y(nodes),
    ];
    console.log(`== ${route}`);
    console.log(outline(nodes).join("\n"));
    const found = findings(events, new URL(base).origin);
    for (const f of found) {
      console.log(`${f.level === "error" ? "FAIL" : "warn"}: ${f.text}`);
    }
    if (found.some((f) => f.level === "error")) failed++;
    else console.log(`ok: ${route}`);
  }
  if (failed) console.log(`FAIL: ${failed} of ${routes.length} route(s)`);
  await flushed();
  process.exit(failed ? 1 : 0);
}

/** Resolves once stdout has written everything (a pipe is async; exit would cut it). */
function flushed() {
  return new Promise<void>((done) => process.stdout.write("", () => done()));
}

/** Default mode: screenshots, a video on --video, then hold on --hold. */
async function shoot(page: Page) {
  const slug = (route: string) =>
    route.replace(/^\/+|\/+$/g, "").replace(/[^\w.-]+/g, "-") || "index";
  let failed = 0;
  // Images not taken: what was asked for isn't all there, so exit 1.
  let missing = 0;
  for (const v of viewports) {
    await page.size(v);
    for (const route of routes) {
      try {
        await page.open(base + route, wait);
      } catch (e) {
        // No image: it would show the last route under this one's name.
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
  // Holding would hide a missing image (and the exit status) behind Ctrl-C.
  if (flags.hold && !missing) {
    // A borrowed devd outlives this script; only a throwaway Dock stops with it.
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

/** ffmpeg for --video: FFMPEG, PATH, or Playwright's. */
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

/**
 * flow.webm: every route in turn at desktop width, from the page's
 * screencast frames, each repeated at 25 fps until the next one came (as
 * Playwright does: its ffmpeg reads only piped JPEGs).
 */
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
  // Playwright's ffmpeg reads JPEGs from a pipe and writes VP9 only.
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
