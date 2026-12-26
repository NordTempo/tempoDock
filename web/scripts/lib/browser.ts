/**
 * A headless Chrome page driven over the DevTools protocol with Node's own
 * WebSocket (no npm packages), for shots.ts: finds a Chrome, opens routes,
 * waits for them to settle and records what the page reported (console,
 * exceptions, responses) as check.ts's events.
 */
import { type ChildProcess, spawn } from "node:child_process";
import {
  accessSync,
  constants,
  existsSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
} from "node:fs";
import { homedir, tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import {
  type AxNode,
  consoleText,
  describe,
  matching,
  type PageEvent,
  type Target,
} from "./check.ts";

const executable = (path: string) => {
  try {
    accessSync(path, constants.X_OK);
    return true;
  } catch {
    return false;
  }
};

/**
 * The Chrome to drive: CHROME, an installed Chrome or Chromium (macOS
 * apps, then the usual Linux names on PATH), then Playwright's newest
 * headless shell. Throws with the platform's install command when none.
 */
export function findChrome(
  env: NodeJS.ProcessEnv = process.env,
  platform = process.platform,
): string {
  if (env.CHROME) return env.CHROME;
  const apps = [
    "Google Chrome.app/Contents/MacOS/Google Chrome",
    "Chromium.app/Contents/MacOS/Chromium",
    "Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
  ];
  const mac =
    platform === "darwin"
      ? ["/Applications", join(homedir(), "Applications")].flatMap((d) =>
          apps.map((a) => join(d, a)),
        )
      : [];
  const onPath = [
    "chromium",
    "chromium-browser",
    "google-chrome",
    "google-chrome-stable",
  ].flatMap((name) =>
    (env.PATH ?? "").split(delimiter).map((d) => join(d, name)),
  );
  const found =
    [...mac, ...onPath].find(executable) ??
    playwrightShells(platform).find(executable);
  if (found) return found;
  const install =
    platform === "darwin"
      ? "brew install --cask google-chrome"
      : "sudo apt install chromium (Debian, Ubuntu) or sudo dnf install chromium (Fedora)";
  throw new Error(
    `no Chrome or Chromium found: ${install}, or pnpm dlx playwright install chromium-headless-shell, or set CHROME to one`,
  );
}

function playwrightShells(platform: NodeJS.Platform) {
  const cache =
    platform === "darwin"
      ? join(homedir(), "Library/Caches/ms-playwright")
      : join(homedir(), ".cache/ms-playwright");
  const dirs = (d: string) => {
    try {
      return readdirSync(d);
    } catch {
      return [];
    }
  };
  return dirs(cache)
    .filter((d) => d.startsWith("chromium_headless_shell-"))
    .sort()
    .reverse()
    .flatMap((d) =>
      dirs(join(cache, d))
        .filter((sub) => sub.startsWith("chrome-headless-shell-"))
        .map((sub) => join(cache, d, sub, "chrome-headless-shell")),
    );
}

/** Whether a process with this id exists, also one of another user's. */
function isRunning(pid: number) {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return !(
      error instanceof Error &&
      "code" in error &&
      error.code === "ESRCH"
    );
  }
}

/**
 * Removes the profiles of killed runs: directories a day old whose run,
 * named in dock-chrome-<pid>-, has ended.
 */
function removeOldProfiles() {
  const day = 24 * 60 * 60 * 1000;
  try {
    for (const entry of readdirSync(tmpdir(), { withFileTypes: true })) {
      if (!entry.isDirectory() || !entry.name.startsWith("dock-chrome-")) {
        continue;
      }
      const pid = /^dock-chrome-(\d+)-/.exec(entry.name)?.[1];
      if (pid && isRunning(Number(pid))) continue;
      const profile = join(tmpdir(), entry.name);
      const { mtimeMs } = statSync(profile, { throwIfNoEntry: false }) ?? {};
      if (mtimeMs && Date.now() - mtimeMs > day) {
        rmSync(profile, { recursive: true, force: true });
      }
    }
  } catch (error) {
    console.warn("could not remove old Chrome profiles:", error);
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
export class Cdp {
  #ws: WebSocket;
  #id = 0;
  #calls = new Map<
    number,
    { done: (m: CdpMessage) => void; no: (e: Error) => void }
  >();
  #handlers = new Map<string, ((p: Record<string, unknown>) => void)[]>();

  private constructor(ws: WebSocket) {
    this.#ws = ws;
    ws.addEventListener("message", (e) => {
      const m: CdpMessage = JSON.parse(String(e.data));
      if (m.id !== undefined) this.#calls.get(m.id)?.done(m);
      else if (m.method) {
        for (const h of this.#handlers.get(m.method) ?? []) h(m.params ?? {});
      }
    });
    ws.addEventListener("close", () => {
      for (const c of this.#calls.values()) c.no(new Error("Chrome closed"));
      this.#calls.clear();
    });
  }

  /** Connects to a DevTools socket, giving up (and closing it) after 10 s. */
  static connect(url: string): Promise<Cdp> {
    const ws = new WebSocket(url);
    return new Promise((ok, no) => {
      const timer = new AbortController();
      sleep(10_000, undefined, { signal: timer.signal, ref: false }).then(
        () => {
          ws.close();
          no(new Error(`connect ${url}: no answer in 10s`));
        },
        () => {},
      );
      ws.addEventListener("open", () => {
        timer.abort();
        ok(new Cdp(ws));
      });
      ws.addEventListener("error", () => {
        timer.abort();
        no(new Error(`connect ${url}`));
      });
    });
  }

  /**
   * Calls a method; the result's shape is the caller's to name. Fails
   * after a minute without a reply.
   */
  send<T = unknown>(method: string, params: object = {}): Promise<T> {
    const id = ++this.#id;
    if (this.#ws.readyState !== WebSocket.OPEN) {
      return Promise.reject(new Error(`${method}: Chrome is gone`));
    }
    return new Promise((ok, no) => {
      const timer = new AbortController();
      sleep(60_000, undefined, { signal: timer.signal, ref: false }).then(
        () => {
          this.#calls.delete(id);
          no(new Error(`${method}: no reply in 60s`));
        },
        () => {},
      );
      this.#calls.set(id, {
        done: (m) => {
          timer.abort();
          this.#calls.delete(id);
          if (m.error) no(new Error(`${method}: ${m.error.message}`));
          else ok(m.result as T);
        },
        no: (e) => {
          timer.abort();
          no(e);
        },
      });
      this.#ws.send(JSON.stringify({ id, method, params }));
    });
  }

  on(event: string, handler: (p: Record<string, unknown>) => void) {
    this.#handlers.set(event, [...(this.#handlers.get(event) ?? []), handler]);
  }

  close() {
    this.#ws.close();
  }
}

/** Evaluates expression in the page and returns its value. */
export async function evaluate<T>(cdp: Cdp, expression: string): Promise<T> {
  const r = await cdp.send<{
    result: { value?: T };
    exceptionDetails?: { exception?: { description?: string }; text: string };
  }>("Runtime.evaluate", {
    expression,
    awaitPromise: true,
    returnByValue: true,
  });
  if (r.exceptionDetails) {
    const d = r.exceptionDetails;
    throw new Error(d.exception?.description?.split("\n")[0] ?? d.text);
  }
  return r.result.value as T;
}

const browsers = new Map<ChildProcess, string>();

/**
 * Kills every Chrome this script started and removes their profiles,
 * one still starting included; safe in process.on("exit").
 */
export function closeBrowsers() {
  for (const chrome of [...browsers.keys()]) kill(chrome);
}

function kill(chrome: ChildProcess) {
  try {
    if (chrome.pid) process.kill(-chrome.pid, "SIGKILL");
  } catch {}
  const profile = browsers.get(chrome);
  if (profile) rmSync(profile, { recursive: true, force: true });
  browsers.delete(chrome);
}

type Req = { method: string; url: string; loader: string; at: number };

type Found = { objectId: string };

export class Page {
  cdp: Cdp;
  /** What the page reported since the last open. */
  events: PageEvent[] = [];
  #chrome: ChildProcess;
  #inFlight = new Map<string, Req>();
  /**
   * Documents (by loaderId, never reused) that fired load, so a route
   * waits for its own. Kept across routes: a #section stays in one.
   */
  #loaded = new Map<string, number>();
  /** Requests by id, for the method a response or failure belongs to. */
  #requests = new Map<string, Req>();
  /** Ids sent before this route's open: what they report is the last route's. */
  #stale = new Set<string>();
  /** The top frame's current document, which a reload (Vite's) replaces. */
  #document = "";
  /**
   * False from navigating until the new document commits: what the old
   * one's scripts log or throw meanwhile isn't this route's.
   */
  #committed = true;
  /** The document being navigated away from, whose requests aren't this route's. */
  #leaving = "";
  #lastChange = Date.now();
  /** The last change by the running settle's deadline: what came after can't undo quiet at it. */
  #lastBefore = Date.now();
  /** The document showing at the running settle's deadline. */
  #documentBefore = "";
  /** The running settle's deadline, and requests in flight then that ended after it. */
  #deadline = Number.POSITIVE_INFINITY;
  #late: Req[] = [];

  private constructor(cdp: Cdp, chrome: ChildProcess) {
    this.cdp = cdp;
    this.#chrome = chrome;
    cdp.on("Page.lifecycleEvent", (p) => {
      if (p.name === "load") this.#loaded.set(String(p.loaderId), Date.now());
    });
    cdp.on("Network.requestWillBeSent", (p) => {
      // Workers' own scripts: Chrome never tells the page they finished.
      if (p.loaderId === "") return;
      const req = p.request as { method: string; url: string };
      const r = {
        method: req.method,
        url: req.url,
        loader: String(p.loaderId),
        at: this.#inFlight.get(String(p.requestId))?.at ?? Date.now(),
      };
      if (!this.#committed && p.loaderId === this.#leaving) {
        this.#stale.add(String(p.requestId));
      }
      this.#requests.set(String(p.requestId), r);
      this.#inFlight.set(String(p.requestId), r);
      this.#touch();
    });
    cdp.on("Network.responseReceived", (p) => {
      const res = p.response as {
        status: number;
        mimeType?: string;
        url: string;
      };
      if (res.mimeType === "text/event-stream") {
        this.#noteLate(String(p.requestId));
        this.#inFlight.delete(String(p.requestId));
      }
      const req = this.#requests.get(String(p.requestId));
      if (!req || this.#stale.has(String(p.requestId))) return;
      this.events.push({
        kind: "response",
        method: req.method,
        url: res.url,
        status: res.status,
      });
    });
    cdp.on("Page.frameNavigated", (p) => {
      const frame = p.frame as { parentId?: string; loaderId?: string };
      if (!frame.parentId) {
        this.#committed = true;
        this.#document = String(frame.loaderId);
        this.#touch();
        for (const [id, r] of this.#inFlight) {
          if (r.loader !== this.#document) this.#noteLate(id);
        }
        for (const m of [this.#inFlight, this.#requests]) {
          for (const [id, r] of m)
            if (r.loader !== this.#document) m.delete(id);
        }
      }
    });
    cdp.on("Network.loadingFinished", (p) => {
      this.#noteLate(String(p.requestId));
      this.#requests.delete(String(p.requestId));
      this.#inFlight.delete(String(p.requestId));
      this.#touch();
    });
    cdp.on("Network.loadingFailed", (p) => {
      const id = String(p.requestId);
      const req = this.#requests.get(id);
      this.#noteLate(id);
      this.#requests.delete(id);
      this.#inFlight.delete(id);
      this.#touch();
      if (!req || this.#stale.has(id)) return;
      this.events.push({
        kind: "failed",
        method: req.method,
        url: req.url,
        error: String(p.errorText),
        canceled: p.canceled === true,
      });
    });
    cdp.on("Runtime.exceptionThrown", (p) => {
      if (!this.#committed) return;
      const d = p.exceptionDetails as {
        exception?: { description?: string };
        text: string;
      };
      this.events.push({
        kind: "exception",
        text: d.exception?.description?.split("\n")[0] ?? d.text,
      });
    });
    cdp.on("Log.entryAdded", (p) => {
      const e = p.entry as { level: string; source: string; text: string };
      if (!this.#committed || e.level !== "error" || e.source === "network") {
        return;
      }
      this.events.push({ kind: "console", level: "error", text: e.text });
    });
    cdp.on("Runtime.consoleAPICalled", (p) => {
      if (!this.#committed) return;
      const args = p.args as { value?: unknown; description?: string }[];
      this.events.push({
        kind: "console",
        level: String(p.type),
        text: consoleText(args),
      });
    });
  }

  /** Starts Chrome with a throwaway profile and connects to its page. */
  static async launch(): Promise<Page> {
    removeOldProfiles();
    const profile = mkdtempSync(join(tmpdir(), `dock-chrome-${process.pid}-`));
    const chrome = spawn(
      findChrome(),
      [
        "--headless",
        "--disable-gpu",
        "--hide-scrollbars",
        "--no-first-run",
        "--no-default-browser-check",
        "--disable-features=BackForwardCache",
        "--remote-debugging-port=0",
        `--user-data-dir=${profile}`,
        "about:blank",
      ],
      { detached: true, stdio: ["ignore", "ignore", "pipe"] },
    );
    browsers.set(chrome, profile);
    let said = "";
    chrome.stderr?.on("data", (b: Buffer) => {
      said = (said + b.toString()).slice(-600);
    });
    const failed = new Promise<never>((_, no) =>
      chrome.once("error", (e) =>
        no(new Error(`starting Chrome: ${e.message}`)),
      ),
    );
    failed.catch(() => {});
    try {
      return await Promise.race([Page.#connect(chrome, profile), failed]);
    } catch (e) {
      kill(chrome);
      if (e instanceof Error && said.trim()) {
        e.message += `: ${said.trim().split("\n").slice(-3).join(" | ")}`;
      }
      throw e;
    }
  }

  /**
   * Connects to a started Chrome's page and sets it up. Chrome gets 90 s
   * to open its port: on a cold CI runner it has taken over 30.
   */
  static async #connect(chrome: ChildProcess, profile: string) {
    let port = "";
    for (let i = 0; i < 900 && !port; i++) {
      await sleep(100);
      if (chrome.exitCode !== null || chrome.signalCode !== null) {
        throw new Error(
          `Chrome exited (${chrome.exitCode ?? chrome.signalCode}) before it started`,
        );
      }
      const file = join(profile, "DevToolsActivePort");
      if (existsSync(file))
        port = readFileSync(file, "utf8").split("\n")[0] ?? "";
    }
    if (!port) throw new Error("Chrome didn't start in 90s");
    const targets: { type: string; webSocketDebuggerUrl: string }[] = await (
      await fetch(`http://127.0.0.1:${port}/json/list`, {
        signal: AbortSignal.timeout(10_000),
      })
    ).json();
    const target = targets.find((t) => t.type === "page");
    if (!target) throw new Error("Chrome has no page");
    const page = new Page(
      await Cdp.connect(target.webSocketDebuggerUrl),
      chrome,
    );
    await Promise.all([
      page.cdp.send("Page.enable"),
      page.cdp.send("Page.setLifecycleEventsEnabled", { enabled: true }),
      page.cdp.send("Network.enable"),
      page.cdp.send("Runtime.enable"),
      page.cdp.send("Log.enable"),
      page.cdp.send("Emulation.setEmulatedMedia", {
        features: [{ name: "prefers-color-scheme", value: "dark" }],
      }),
    ]);
    const { frameTree } = await page.cdp.send<{
      frameTree: { frame: { loaderId: string } };
    }>("Page.getFrameTree");
    page.#document = frameTree.frame.loaderId;
    return page;
  }

  /** Kills Chrome and removes its profile; safe in process.on("exit"). */
  close() {
    kill(this.#chrome);
  }

  /** Sizes the page to a viewport; a mobile one has a touch screen, no mouse. */
  async size(v: {
    width: number;
    height: number;
    scale: number;
    mobile: boolean;
  }) {
    await this.cdp.send("Emulation.setTouchEmulationEnabled", {
      enabled: v.mobile,
    });
    return this.cdp.send("Emulation.setDeviceMetricsOverride", {
      width: v.width,
      height: v.height,
      deviceScaleFactor: v.scale,
      mobile: v.mobile,
    });
  }

  /**
   * Opens url and waits, within 15 s, for it to settle: the document now
   * showing has loaded, no request is in flight, and none came or went
   * for 500 ms. Then its fonts (at most 5 s) and `wait` ms more, after
   * which whatever that let in (a reload, a fetch) must finish too.
   * Clears `events` first; whatever isn't done in time adds a "pending"
   * event, so an unfinished look isn't taken for a clean one. Throws when
   * the page doesn't even start loading, so nothing captures the last
   * route in its place.
   */
  async open(url: string, wait: number) {
    this.events = [];
    const until = Date.now() + 15_000;
    this.#stale = new Set(this.#requests.keys());
    this.#leaving = this.#document;
    this.#document = "";
    this.#committed = false;
    const navigating = this.cdp.send<{
      loaderId?: string;
      errorText?: string;
    }>("Page.navigate", { url });
    navigating.catch(() => {});
    const stay = (e: unknown) => {
      this.#document ||= this.#leaving;
      return e;
    };
    const nav = await Promise.race([
      navigating,
      sleep(Math.max(0, until - Date.now())).then(() => undefined),
    ]).catch((e) => {
      throw stay(e);
    });
    if (!nav || nav.errorText) {
      throw stay(
        new Error(
          `${url}: ${nav ? nav.errorText : "didn't start loading in 15s"}`,
        ),
      );
    }
    if (nav.loaderId && !this.#document) this.#document = nav.loaderId;
    if (!nav.loaderId) {
      this.#committed = true;
      this.#document ||= this.#leaving;
    }
    await this.#settle(until, true);
    const fonts = await evaluate<boolean>(
      this.cdp,
      "Promise.race([document.fonts.ready.then(() => true), new Promise((r) => setTimeout(() => r(false), 5000))])",
    ).catch(() => undefined);
    if (fonts === false) this.events.push({ kind: "pending", what: "fonts" });
    await sleep(wait);
    await this.#settle(Math.max(until, Date.now() + 2_000), false);
  }

  /**
   * Waits for the document now showing (a reload replaces it; a #section
   * has none) to load and its requests to finish, and with `quiet` for
   * 500 ms without a request that end by `until`. Adds "pending" events
   * for whatever is still outstanding at `until`.
   */
  /** Notes network activity now. */
  #touch() {
    const now = Date.now();
    this.#lastChange = now;
    if (now <= this.#deadline) {
      this.#lastBefore = now;
      this.#documentBefore = this.#document;
    }
  }

  /** Keeps a request that was still in flight at the deadline, though it ends now. */
  #noteLate(id: string) {
    const r = this.#inFlight.get(id);
    if (r && r.at <= this.#deadline && Date.now() > this.#deadline) {
      this.#late.push(r);
    }
  }

  async #settle(until: number, quiet: boolean) {
    this.#deadline = until;
    this.#late = [];
    this.#lastBefore = this.#lastChange;
    this.#documentBefore = this.#document;
    try {
      await this.#settleBy(until, quiet);
    } finally {
      this.#deadline = Number.POSITIVE_INFINITY;
    }
  }

  async #settleBy(until: number, quiet: boolean) {
    const loading = () => {
      const doc = Date.now() > until ? this.#documentBefore : this.#document;
      const at = this.#loaded.get(doc);
      return !!doc && !(at !== undefined && at <= until);
    };
    const outstanding = () => [
      ...[...this.#inFlight.values()].filter((r) => r.at <= until),
      ...this.#late,
    ];
    const quietBy = () => {
      const last = Date.now() > until ? this.#lastBefore : this.#lastChange;
      return Date.now() - last >= 500 && last + 500 <= until;
    };
    const settled = () =>
      !loading() && outstanding().length === 0 && (!quiet || quietBy());
    while (!settled()) {
      if (Date.now() > until) {
        if (loading()) this.events.push({ kind: "pending", what: "load" });
        for (const r of outstanding()) {
          this.events.push({ kind: "pending", method: r.method, url: r.url });
        }
        if (quiet && !loading() && outstanding().length === 0) {
          this.events.push({ kind: "pending", what: "quiet" });
        }
        return;
      }
      await sleep(50);
    }
  }

  /**
   * The one enabled control t names, once the page has it. Throws after
   * 10 s, saying whether none or several matched.
   */
  async #find(t: Target): Promise<Found> {
    let why = "";
    for (const until = Date.now() + 10_000; Date.now() < until; ) {
      const { nodes } = await this.cdp.send<{ nodes: AxNode[] }>(
        "Accessibility.getFullAXTree",
      );
      const found = matching(nodes, t);
      const [one] = found;
      if (one && found.length === 1) {
        const { object } = await this.cdp.send<{
          object: { objectId: string };
        }>("DOM.resolveNode", { backendNodeId: one });
        return object;
      }
      why = found.length ? `${found.length} of them` : "none enabled";
      await sleep(100);
    }
    throw new Error(`${describe(t)}: ${why} after 10s`);
  }

  /** Runs fn, a function's source with the control as `this`, on what t names. */
  async #on<T>(node: Found, fn: string, ...args: unknown[]): Promise<T> {
    const r = await this.cdp.send<{
      result: { value: T };
      exceptionDetails?: { text: string };
    }>("Runtime.callFunctionOn", {
      objectId: node.objectId,
      functionDeclaration: fn,
      arguments: args.map((value) => ({ value })),
      awaitPromise: true,
      returnByValue: true,
    });
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.text);
    return r.result.value;
  }

  /**
   * Clicks what t names with the mouse, where a person would: a control
   * that is covered, moving or off the page for 10 s fails.
   */
  async click(t: Target) {
    for (const until = Date.now() + 10_000; ; await sleep(100)) {
      const at = await this.#on<{ x: number; y: number } | null>(
        await this.#find(t),
        `async function () {
          this.scrollIntoView({ block: "center", behavior: "instant" });
          const box = () => this.getBoundingClientRect();
          const was = box();
          await new Promise((r) => setTimeout(r, 50));
          const b = box();
          if (!b.width || b.x !== was.x || b.y !== was.y) return null;
          const x = b.x + b.width / 2, y = b.y + b.height / 2;
          const top = document.elementFromPoint(x, y);
          const hit = top && (this.contains(top) || top.closest("label")?.control === this);
          return hit ? { x, y } : null;
        }`,
      ).catch(() => null);
      if (at) {
        const mouse = (type: string) =>
          this.cdp.send("Input.dispatchMouseEvent", {
            type,
            ...at,
            button: type === "mouseMoved" ? "none" : "left",
            clickCount: type === "mouseMoved" ? 0 : 1,
          });
        await mouse("mouseMoved");
        await mouse("mousePressed");
        await mouse("mouseReleased");
        return;
      }
      if (Date.now() > until) {
        throw new Error(`${describe(t)}: covered or moving for 10s`);
      }
    }
  }

  /** Replaces the text of the field t names by typing. */
  async fill(t: Target, text: string) {
    await this.click(t);
    await this.#on(await this.#find(t), "function () { this.select?.(); }");
    await this.cdp.send("Input.insertText", { text });
  }

  /** Picks the option with this value or label in the select t names. */
  async choose(t: Target, value: string) {
    const picked = await this.#on<boolean>(
      await this.#find(t),
      `function (value) {
        const option = [...this.options].find((o) => (o.value === value || o.label === value) && !o.disabled);
        if (!option) return false;
        this.value = option.value;
        this.dispatchEvent(new Event("change", { bubbles: true }));
        return true;
      }`,
      value,
    );
    if (!picked) throw new Error(`${describe(t)} has no option ${value}`);
  }

  /** Presses Enter in whatever has the focus. */
  async enter() {
    const key = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
    await this.cdp.send("Input.dispatchKeyEvent", {
      type: "keyDown",
      text: "\r",
      ...key,
    });
    await this.cdp.send("Input.dispatchKeyEvent", { type: "keyUp", ...key });
  }

  /**
   * Waits up to 10 s for no request to be in flight, and none for 500 ms:
   * what the last action led to has then reported to `events`.
   */
  async settled() {
    await this.#settle(Date.now() + 10_000, true);
  }

  /** Waits up to 15 s for the page to show text, or 10 s for a control. */
  async sees(what: string | Target) {
    if (typeof what !== "string") {
      await this.#find(what);
      return;
    }
    const shown = `document.body.innerText.includes(${JSON.stringify(what)})`;
    for (const until = Date.now() + 15_000; Date.now() < until; ) {
      if (await evaluate<boolean>(this.cdp, shown).catch(() => false)) return;
      await sleep(100);
    }
    throw new Error(`the page never showed "${what}"`);
  }

  /** Signs in through the UI's own origin (base), as the seed's user. */
  async signIn(base: string, email: string, password: string) {
    await this.open(`${base}/login`, 0);
    const status = await evaluate<number>(
      this.cdp,
      `fetch("/api/v1/auth/login", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(${JSON.stringify({ email, password })}) }).then((r) => r.status)`,
    );
    if (status >= 300) throw new Error(`sign-in answered ${status}`);
  }
}
