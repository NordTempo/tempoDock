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
} from "node:fs";
import { homedir, tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { consoleText, type PageEvent } from "./check.ts";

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
  // Playwright's cache only when nothing installed works.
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

/** Playwright's cached headless shells, newest first. */
function playwrightShells(platform: NodeJS.Platform) {
  const cache =
    platform === "darwin"
      ? join(homedir(), "Library/Caches/ms-playwright")
      : join(homedir(), ".cache/ms-playwright");
  // A stray file where a version dir should be is skipped, not fatal.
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
    // Chrome gone: no call waits for a reply that can't come.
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
        () => {}, // connected or failed first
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
    // A closed socket drops what it's sent without a word.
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
        () => {}, // answered first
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

/** Every Chrome launched and not closed yet, with its profile. */
const browsers = new Map<ChildProcess, string>();

/**
 * Kills every Chrome this script started and removes their profiles,
 * one still starting included; safe in process.on("exit").
 */
export function closeBrowsers() {
  for (const chrome of [...browsers.keys()]) kill(chrome);
}

/** Kills one Chrome's process group and removes its profile. */
function kill(chrome: ChildProcess) {
  try {
    if (chrome.pid) process.kill(-chrome.pid, "SIGKILL");
  } catch {
    // already gone
  }
  const profile = browsers.get(chrome);
  if (profile) rmSync(profile, { recursive: true, force: true });
  browsers.delete(chrome);
}

/** A page in a headless Chrome of its own, dark, recording PageEvents. */
/** A request, and the document (loaderId) it was sent for. */
type Req = { method: string; url: string; loader: string; at: number };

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
    // Requests in flight, so a page counts as loaded once its data came.
    // Event streams never finish and don't count.
    cdp.on("Network.requestWillBeSent", (p) => {
      const req = p.request as { method: string; url: string };
      const r = {
        method: req.method,
        url: req.url,
        loader: String(p.loaderId),
        // A redirect's next hop keeps its id, and when the request began.
        at: this.#inFlight.get(String(p.requestId))?.at ?? Date.now(),
      };
      // Sent by the old document while the new one hasn't committed
      // (the new one's own request carries the new loader).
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
        // A stream is done once its headers come; ones that come only
        // after a settle's deadline were pending at it.
        this.#noteLate(String(p.requestId));
        this.#inFlight.delete(String(p.requestId));
      }
      // Not this route's: sent before it, or by a document since replaced.
      const req = this.#requests.get(String(p.requestId));
      if (!req || this.#stale.has(String(p.requestId))) return;
      this.events.push({
        kind: "response",
        method: req.method,
        url: res.url,
        status: res.status,
      });
    });
    // A new document (Vite reloading after optimizing a dependency, say)
    // ends the old one's requests without a word.
    cdp.on("Page.frameNavigated", (p) => {
      const frame = p.frame as { parentId?: string; loaderId?: string };
      if (!frame.parentId) {
        this.#committed = true;
        this.#document = String(frame.loaderId);
        this.#touch();
        // The new document's own request (its body may still fail) stays.
        // One pending at a settle's deadline stays reported as late.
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
      // Not this route's: sent before it, or by a document since replaced
      // (a reload fails its requests with ERR_NETWORK_CHANGED).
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
    // What the browser itself logs as an error (a script CSP blocked,
    // say); a failed request's own line is left to loadingFailed.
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
    const profile = mkdtempSync(join(tmpdir(), "dock-chrome-"));
    const chrome = spawn(
      findChrome(),
      [
        "--headless",
        "--disable-gpu",
        "--hide-scrollbars",
        "--no-first-run",
        "--no-default-browser-check",
        // A page left for the next route goes, with its connections: in
        // the back/forward cache its live event stream stays open, and a
        // few of those fill Chrome's six per host, so later routes wait.
        "--disable-features=BackForwardCache",
        "--remote-debugging-port=0",
        `--user-data-dir=${profile}`,
        "about:blank",
      ],
      { detached: true, stdio: ["ignore", "ignore", "pipe"] },
    );
    browsers.set(chrome, profile);
    // Its last words, for when it doesn't start (read on, so it never
    // blocks on a full pipe).
    let said = "";
    chrome.stderr?.on("data", (b: Buffer) => {
      said = (said + b.toString()).slice(-600);
    });
    // A CHROME that's missing or not executable fails here, not later.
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

  /** Connects to a started Chrome's page and sets it up. */
  static async #connect(chrome: ChildProcess, profile: string) {
    let port = "";
    // 30 s: a first start on a fresh machine (CI) builds its caches.
    for (let i = 0; i < 300 && !port; i++) {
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
    if (!port) throw new Error("Chrome didn't start");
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

  /** Sizes the page to a viewport. */
  size(v: { width: number; height: number; scale: number; mobile: boolean }) {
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
    // What requests from before this route report is the last route's.
    // (No clearing in flight here: a #section keeps its document's.)
    this.#stale = new Set(this.#requests.keys());
    // Set by frameNavigated from here on (in whatever order it comes
    // relative to navigate's reply); the reply only fills it in if empty.
    this.#leaving = this.#document;
    this.#document = "";
    this.#committed = false;
    const navigating = this.cdp.send<{
      loaderId?: string;
      errorText?: string;
    }>("Page.navigate", { url });
    // Given up on below, it may still reject later; nobody awaits it then.
    navigating.catch(() => {});
    // On any failure: still on the old document unless a new one
    // committed meanwhile, and the next open must know whose requests
    // are left over.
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
    // No loader: a same-document navigation, which commits at once and
    // stays in the document it left. Only this reply says so: the old
    // document's own pushState looks the same as an event.
    if (!nav.loaderId) {
      this.#committed = true;
      this.#document ||= this.#leaving;
    }
    await this.#settle(until, true);
    // A font that never arrives would hold fonts.ready forever.
    // A document replaced meanwhile aborts the call: no word on fonts
    // either way, and the settle below waits for the new one.
    const fonts = await evaluate<boolean>(
      this.cdp,
      "Promise.race([document.fonts.ready.then(() => true), new Promise((r) => setTimeout(() => r(false), 5000))])",
    ).catch(() => undefined);
    if (fonts === false) this.events.push({ kind: "pending", what: "fonts" });
    await sleep(wait);
    // A grace of 2 s past the deadline: the wait may have outlasted it.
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
    // Loaded by the deadline, not merely by the time of a late poll; and
    // past it, the document showing then, not one that replaced it since.
    const loading = () => {
      const doc = Date.now() > until ? this.#documentBefore : this.#document;
      const at = this.#loaded.get(doc);
      return !!doc && !(at !== undefined && at <= until);
    };
    // What was in flight at until, however late the poll that notices
    // (#late: ended after it); one sent after it is new work.
    const outstanding = () => [
      ...[...this.#inFlight.values()].filter((r) => r.at <= until),
      ...this.#late,
    ];
    // 500 ms without a change, ending by until; past it, judged by the
    // changes up to it (one after it is new work, as above).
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
