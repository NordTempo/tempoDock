/**
 * Screenshots of Dock's UI, for agents showing a UI change: starts its own
 * daemon on the fake runtime (free ports, its own data dir under /tmp),
 * seeds it with the public demo's projects (`dock-demo -seed`), serves the
 * UI (Vite from web/src, or the built web/dist embedded in the binary),
 * signs in and shoots each route at desktop and phone width, dark. It
 * stops only the processes it started. Usage (from the repo root):
 *
 *   node web/scripts/shots.ts '/$org/$project/$environment/$service/logs' /acme/inbox
 *   node web/scripts/shots.ts --help
 *
 * Routes are paths as in docs/feature-map.md: $org, $project,
 * $environment and $service become the seed's acme, shop, production and
 * web unless --param says otherwise. Talks to Chromium over the DevTools
 * protocol with Node's own WebSocket, so it needs no npm packages.
 */
import {
  type ChildProcess,
  execFileSync,
  spawn,
  spawnSync,
} from "node:child_process";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createServer } from "node:net";
import { homedir } from "node:os";
import { join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { parseArgs } from "node:util";

const repo = resolve(import.meta.dirname, "../..");

const usage = `node web/scripts/shots.ts [flags] [route ...]

Screenshots of each route at desktop (1440x900) and phone (390x844) width,
dark mode, into --out as <route>.desktop.png and <route>.phone.png.

  --out DIR         where the images go (default .data/shots; older shots
                    there are removed first)
  --ui dev|built    dev: Vite serves web/src (default); built: the UI in
                    web/dist, embedded at build (run make web first)
  --param k=v       a route parameter: org, project, environment, service
                    (default acme, shop, production, web); repeatable
  --only desktop|phone   one width
  --no-seed         an empty Dock (only the first user)
  --video           also flow.webm: the routes one after another, desktop
  --hold            keep everything running after the shots, until Ctrl-C
  --wait MS         extra time after a page settles (default 300)

With no route it shoots the projects page, a project, a service and its
logs. Needs Go, pnpm install in web/ and a Chromium (CHROME, default
Playwright's cached headless shell).`;

const { values: flags, positionals } = parseArgs({
  allowPositionals: true,
  options: {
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
if (flags.ui !== "dev" && flags.ui !== "built") fail("--ui is dev or built");

/** The seed's first user (cmd/dock-demo), who signs in. */
const email = "ada@acme.example";

const params: Record<string, string> = {
  org: "acme",
  project: "shop",
  environment: "production",
  service: "web",
};
for (const p of flags.param) {
  const [k, v] = p.split("=");
  if (!k || !v) fail(`--param ${p}: want key=value`);
  params[k] = v;
}

const routes = (
  positionals.length > 0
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

const viewports = [
  { name: "desktop", width: 1440, height: 900, scale: 1, mobile: false },
  { name: "phone", width: 390, height: 844, scale: 2, mobile: true },
].filter((v) => !flags.only || v.name === flags.only);
if (viewports.length === 0) fail("--only is desktop or phone");

// Older shots go first, so a run that fails early leaves none behind.
// Only this script's own files: --out may be any directory.
mkdirSync(flags.out, { recursive: true });
for (const f of readdirSync(flags.out)) {
  if (/\.(desktop|phone)\.png$|^flow\.webm$/.test(f)) {
    rmSync(join(flags.out, f));
  }
}

// Everything this run started, stopped on exit by process group; once
// exiting, their deaths are expected.
const started: ChildProcess[] = [];
let exiting = false;
const state = mkdtempSync("/tmp/dock-shots-");

function fail(msg: string): never {
  console.error(`shots: ${msg}`);
  process.exit(1);
}

/** Stops what this run started and removes its data dir. */
function cleanup() {
  exiting = true;
  for (const child of started.reverse()) {
    if (child.pid && child.exitCode === null) {
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {
        // already gone
      }
    }
  }
  rmSync(state, { recursive: true, force: true });
}
process.on("exit", cleanup);
for (const sig of ["SIGINT", "SIGTERM"] as const) {
  process.on(sig, () => process.exit(130));
}

/** Starts a process in its own group, logging to the state dir. */
function start(
  name: string,
  cmd: string,
  args: string[],
  env = {},
  cwd = repo,
) {
  const log = join(state, `${name}.log`);
  writeFileSync(log, "");
  const child = spawn(cmd, args, {
    cwd,
    detached: true,
    env: { ...process.env, ...env },
    stdio: ["ignore", "pipe", "pipe"],
  });
  for (const s of [child.stdout, child.stderr]) {
    s?.on("data", (d: Buffer) => writeFileSync(log, d, { flag: "a" }));
  }
  child.on("exit", (code) => {
    if (code !== null && code !== 0 && !exiting) {
      console.error(readFileSync(log, "utf8").slice(-3000));
      fail(`${name} exited with ${code}`);
    }
  });
  started.push(child);
  return child;
}
/** A free TCP port on loopback. */
function freePort(): Promise<number> {
  return new Promise((ok, no) => {
    const srv = createServer();
    srv.on("error", no);
    srv.listen(0, "127.0.0.1", () => {
      const addr = srv.address();
      srv.close(() =>
        typeof addr === "object" && addr ? ok(addr.port) : no(addr),
      );
    });
  });
}

/** Waits until url answers 200, for up to `seconds`. */
async function waitFor(url: string, seconds: number) {
  for (let i = 0; i < seconds * 5; i++) {
    try {
      if ((await fetch(url)).ok) return;
    } catch {
      // not up yet
    }
    await sleep(200);
  }
  fail(`${url} didn't answer in ${seconds}s`);
}

/** The Chromium to drive: CHROME, or Playwright's newest headless shell. */
function chromium() {
  if (process.env.CHROME) return process.env.CHROME;
  const cache = join(homedir(), ".cache/ms-playwright");
  const dirs = existsSync(cache)
    ? readdirSync(cache)
        .filter((d) => d.startsWith("chromium_headless_shell-"))
        .sort()
    : [];
  const dir = dirs.at(-1);
  const bin =
    dir &&
    join(cache, dir, "chrome-headless-shell-linux64/chrome-headless-shell");
  if (!bin || !existsSync(bin)) {
    fail(
      "no Chromium: set CHROME, or `pnpm dlx playwright install chromium-headless-shell`",
    );
  }
  return bin;
}

/** ffmpeg for --video: FFMPEG, PATH, or Playwright's. */
function ffmpeg() {
  if (process.env.FFMPEG) return process.env.FFMPEG;
  try {
    return execFileSync("which", ["ffmpeg"], { encoding: "utf8" }).trim();
  } catch {
    const cache = join(homedir(), ".cache/ms-playwright");
    const dir = readdirSync(cache)
      .filter((d) => d.startsWith("ffmpeg-"))
      .at(-1);
    return dir
      ? join(cache, dir, "ffmpeg-linux")
      : fail("no ffmpeg; set FFMPEG");
  }
}

type CdpMessage = {
  id?: number;
  method?: string;
  params?: Record<string, unknown>;
  result?: unknown;
  error?: { message: string };
};

/** A DevTools protocol connection to one page. */
class Cdp {
  #ws: WebSocket;
  #id = 0;
  #calls = new Map<number, (m: CdpMessage) => void>();
  #handlers = new Map<string, ((p: Record<string, unknown>) => void)[]>();

  private constructor(ws: WebSocket) {
    this.#ws = ws;
    ws.addEventListener("message", (e) => {
      const m: CdpMessage = JSON.parse(String(e.data));
      if (m.id !== undefined) this.#calls.get(m.id)?.(m);
      else if (m.method) {
        for (const h of this.#handlers.get(m.method) ?? []) h(m.params ?? {});
      }
    });
  }

  static connect(url: string): Promise<Cdp> {
    const ws = new WebSocket(url);
    return new Promise((ok, no) => {
      ws.addEventListener("open", () => ok(new Cdp(ws)));
      ws.addEventListener("error", () => no(new Error(`connect ${url}`)));
    });
  }

  /** Calls a method; the result's shape is the caller's to name. */
  send<T = unknown>(method: string, params: object = {}): Promise<T> {
    const id = ++this.#id;
    this.#ws.send(JSON.stringify({ id, method, params }));
    return new Promise((ok, no) => {
      this.#calls.set(id, (m) => {
        this.#calls.delete(id);
        if (m.error) no(new Error(`${method}: ${m.error.message}`));
        else ok(m.result as T);
      });
    });
  }

  on(event: string, handler: (p: Record<string, unknown>) => void) {
    this.#handlers.set(event, [...(this.#handlers.get(event) ?? []), handler]);
  }

  /** Resolves on the next `event`. */
  once(event: string) {
    return new Promise<void>((ok) => {
      const handlers = this.#handlers.get(event) ?? [];
      const h = () => {
        this.#handlers.set(
          event,
          (this.#handlers.get(event) ?? []).filter((x) => x !== h),
        );
        ok();
      };
      this.#handlers.set(event, [...handlers, h]);
    });
  }

  close() {
    this.#ws.close();
  }
}

// --- The daemon -----------------------------------------------------------

console.log(`shots: building dock and dock-demo (${state})`);
if (flags.ui === "built" && !existsSync(join(repo, "web/dist/index.html"))) {
  fail("--ui built needs web/dist: run make web first");
}
const bin = join(state, "bin");
mkdirSync(bin);
execFileSync(
  "go",
  ["build", "-o", `${bin}/`, "./cmd/dock", "./cmd/dock-demo"],
  {
    cwd: repo,
    stdio: "inherit",
  },
);

const [api, internal, pub, traffic, tunnel, ingest, stats, status] =
  await Promise.all(Array.from({ length: 8 }, freePort));
const [storeA, storeT, otlp, registry, gateway, hooks, http, https] =
  await Promise.all(Array.from({ length: 8 }, freePort));
const local = (p?: number) => `"127.0.0.1:${p}"`;
const data = join(state, "data");
mkdirSync(join(state, "releases"), { recursive: true });
// The analytics store must exist as a file for analytics to start; the
// fake runtime runs its own store in its place.
writeFileSync(join(state, "no-store"), "");
const config = join(state, "config.toml");
// Every listener on a free port, so this never meets `make dev` or
// another run on the same machine.
writeFileSync(
  config,
  `data_dir = "${data}"
listen = ${local(api)}
internal_listen = ${local(internal)}
public_listen = ${local(pub)}
public_ip = "203.0.113.10"
base_domain = "localhost"
[caddy]
admin_socket = "${state}/caddy.sock"
upstreams_dir = "${state}/upstreams"
http_port = ${http}
https_port = ${https}
disable_tls = true
traffic_listen = ${local(traffic)}
tunnel_port = ${tunnel}
[analytics]
store_binary = "${state}/no-store"
ingest_listen = ${local(ingest)}
stats_listen = ${local(stats)}
store_port = ${storeA}
[traces]
store_port = ${storeT}
ingest_listen = ${local(otlp)}
[status]
listen = ${local(status)}
[registry]
listen = ${local(registry)}
gateway_listen = ${local(gateway)}
storage_dir = "${state}/registry"
config_dir = "${state}/registry-config"
[hooks]
listen = ${local(hooks)}
[updates]
source = "${state}/releases"
`,
);

const fakeEnv = { DOCK_FAKE_RUNTIME: "1" };
// bootstrap prints the first user's password once, on stderr.
const boot = spawnSync(
  join(bin, "dock"),
  ["admin", "bootstrap", "--config", config, "--email", email],
  { env: { ...process.env, ...fakeEnv }, encoding: "utf8" },
);
const password = /with password (\S+) \(shown once\)/.exec(boot.stderr)?.[1];
if (!password) fail(`dock admin bootstrap: ${boot.stderr}`);

const spool = join(state, "spool.jsonl");
start("dock", join(bin, "dock"), ["serve", "--config", config], {
  ...fakeEnv,
  DOCK_FAKE_LOGS: join(repo, "deploy/demo/logs.txt"),
  DOCK_FAKE_FINDINGS: join(repo, "deploy/demo/findings.jsonl"),
  DOCK_FAKE_SPOOL: spool,
  DOCK_FAKE_PENDING_DOMAINS: "blog.example.com",
});
const daemon = `http://127.0.0.1:${api}`;
await waitFor(`${daemon}/api/v1/health`, 60);
if (!flags["no-seed"]) {
  console.log("shots: seeding the demo's projects");
  const seeded = spawnSync(
    join(bin, "dock-demo"),
    ["-seed", daemon, "-password", password, "-spool", spool],
    { encoding: "utf8" },
  );
  if (seeded.status !== 0) fail(`dock-demo -seed: ${seeded.stderr}`);
}

// --- The UI -----------------------------------------------------------------

let base = daemon;
if (flags.ui === "dev") {
  const port = await freePort();
  start(
    "vite",
    join(repo, "web/node_modules/.bin/vite"),
    ["--port", String(port), "--strictPort", "--host", "127.0.0.1"],
    { DOCK_API: daemon },
    join(repo, "web"),
  );
  base = `http://127.0.0.1:${port}`;
  await waitFor(base, 60);
}

// --- The browser ------------------------------------------------------------

const profile = join(state, "chrome");
start("chrome", chromium(), [
  "--headless",
  "--disable-gpu",
  "--hide-scrollbars",
  "--remote-debugging-port=0",
  `--user-data-dir=${profile}`,
  "about:blank",
]);
let devtools = "";
for (let i = 0; i < 100 && !devtools; i++) {
  await sleep(100);
  const file = join(profile, "DevToolsActivePort");
  if (existsSync(file))
    devtools = readFileSync(file, "utf8").split("\n")[0] ?? "";
}
if (!devtools) fail("Chromium didn't start");
const targets: { type: string; webSocketDebuggerUrl: string }[] = await (
  await fetch(`http://127.0.0.1:${devtools}/json/list`)
).json();
const target = targets.find((t) => t.type === "page");
if (!target) fail("Chromium has no page");
const page = await Cdp.connect(target.webSocketDebuggerUrl);

// Requests in flight, so a shot waits for the page's data. Event
// streams never finish and don't count.
const inFlight = new Map<string, string>();
let lastChange = Date.now();
let problems: string[] = [];
page.on("Network.requestWillBeSent", (p) => {
  const req = p.request as { url: string };
  inFlight.set(String(p.requestId), req.url);
  lastChange = Date.now();
});
page.on("Network.responseReceived", (p) => {
  const res = p.response as { mimeType?: string };
  if (res.mimeType === "text/event-stream")
    inFlight.delete(String(p.requestId));
});
for (const done of ["Network.loadingFinished", "Network.loadingFailed"]) {
  page.on(done, (p) => {
    inFlight.delete(String(p.requestId));
    lastChange = Date.now();
  });
}
page.on("Runtime.exceptionThrown", (p) => {
  const d = p.exceptionDetails as {
    exception?: { description?: string };
    text: string;
  };
  problems.push(d.exception?.description?.split("\n")[0] ?? d.text);
});
page.on("Runtime.consoleAPICalled", (p) => {
  if (p.type !== "error") return;
  const args = p.args as { value?: unknown; description?: string }[];
  problems.push(args.map((a) => String(a.value ?? a.description)).join(" "));
});
await Promise.all([
  page.send("Page.enable"),
  page.send("Network.enable"),
  page.send("Runtime.enable"),
  page.send("Emulation.setEmulatedMedia", {
    features: [{ name: "prefers-color-scheme", value: "dark" }],
  }),
]);

/** Opens url and waits for it to load and go quiet. */
async function open(url: string) {
  const loaded = page.once("Page.loadEventFired");
  // The last page's requests end with it, some without saying so.
  inFlight.clear();
  const nav = await page.send<{ loaderId?: string; errorText?: string }>(
    "Page.navigate",
    { url },
  );
  if (nav.errorText) fail(`${url}: ${nav.errorText}`);
  // Only a new document fires load; a #section on the same page doesn't.
  if (nav.loaderId) await Promise.race([loaded, sleep(15_000)]);
  const until = Date.now() + 15_000;
  while (inFlight.size > 0 || Date.now() - lastChange < 500) {
    if (Date.now() > until) {
      console.log(
        `shots: ${url} still loading after 15s: ${[...inFlight.values()].join(", ")}`,
      );
      break;
    }
    await sleep(100);
  }
  await page.send("Runtime.evaluate", {
    expression: "document.fonts.ready.then(() => true)",
    awaitPromise: true,
  });
  await sleep(Number(flags.wait));
}

// Sign in as the seed's first user, through the UI's own origin.
await open(`${base}/login`);
const signIn = await page.send<{ result: { value: number } }>(
  "Runtime.evaluate",
  {
    expression: `fetch("/api/v1/auth/login", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(${JSON.stringify({ email, password })}) }).then((r) => r.status)`,
    awaitPromise: true,
    returnByValue: true,
  },
);
if (signIn.result.value >= 300) fail(`sign-in answered ${signIn.result.value}`);

// --- The shots --------------------------------------------------------------

const slug = (route: string) =>
  route.replace(/^\/+|\/+$/g, "").replace(/[^\w.-]+/g, "-") || "index";

/** Sizes the page to a viewport. */
const size = (v: (typeof viewports)[number]) =>
  page.send("Emulation.setDeviceMetricsOverride", {
    width: v.width,
    height: v.height,
    deviceScaleFactor: v.scale,
    mobile: v.mobile,
  });

let failed = 0;
for (const v of viewports) {
  await size(v);
  for (const route of routes) {
    problems = [];
    await open(base + route);
    const shot = await page.send<{ data: string }>("Page.captureScreenshot", {
      format: "png",
    });
    const file = join(flags.out, `${slug(route)}.${v.name}.png`);
    writeFileSync(file, Buffer.from(shot.data, "base64"));
    const note = problems.length
      ? `  ${problems.length} error(s): ${problems[0]}`
      : "";
    if (problems.length) failed++;
    console.log(`shots: ${file}${note}`);
  }
}

if (flags.video) await record();

/**
 * flow.webm: every route in turn at desktop width, from the page's
 * screencast frames, each repeated at 25 fps until the next one came (as
 * Playwright does: its ffmpeg reads only piped JPEGs).
 */
async function record() {
  const desktop = viewports.find((v) => v.name === "desktop") ?? viewports[0];
  if (desktop) await size(desktop);
  const frames: { jpeg: Buffer; at: number }[] = [];
  page.on("Page.screencastFrame", (p) => {
    frames.push({
      jpeg: Buffer.from(String(p.data), "base64"),
      at: Date.now(),
    });
    void page.send("Page.screencastFrameAck", { sessionId: p.sessionId });
  });
  await page.send("Page.startScreencast", { format: "jpeg", quality: 85 });
  for (const route of routes) {
    await open(base + route);
    await sleep(1500);
  }
  await page.send("Page.stopScreencast");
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

if (flags.hold) {
  console.log(
    `shots: holding ${base} (sign in as ${email} / ${password}); Ctrl-C stops it`,
  );
  await new Promise(() => {});
}
page.close();
if (failed) console.log(`shots: ${failed} page(s) logged errors (above)`);
process.exit(0);
