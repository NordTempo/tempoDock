/**
 * A seeded Dock on the fake runtime, for seeing a change in the real app:
 * `dock serve` on free ports with its own data dir, HOME and config (so it
 * never reads a personal `dock` context), seeded with the public demo's
 * projects (`dock-demo -seed`), and Vite serving web/src against it.
 *
 * Two users: scripts/dev/devd keeps one running per worktree (`ensure`,
 * `stop`, `locked`), and web/scripts/shots.ts reuses it or boots a throwaway one
 * (`boot` with persistent false) that dies with the script. No Docker.
 */
import {
  type ChildProcess,
  execFileSync,
  spawn,
  spawnSync,
} from "node:child_process";
import { createHash } from "node:crypto";
import {
  chmodSync,
  closeSync,
  existsSync,
  lstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve, sep } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

export const repo = resolve(import.meta.dirname, "../../..");
const web = join(repo, "web");

/** The seed's first user (cmd/dock-demo), and the org it builds. */
export const seedEmail = "ada@acme.example";
export const seedOrg = "acme";

/** A process an instance started, and how to tell it is still ours. */
type Proc = { name: string; pid: number; marker: string };

/** One running Dock; devd keeps it as state.json in its dir. */
export type Instance = {
  repo: string;
  dir: string;
  /** The daemon's API (and the built UI it embeds). */
  api: string;
  /** Vite serving web/src, when started with one. */
  ui?: string;
  /** The bootstrap's operator token; DOCK_TOKEN. */
  token: string;
  email: string;
  password: string;
  /** Go build ID of the dock binary it runs. */
  buildId: string;
  procs: Proc[];
  started: string;
};

/** What `ensure` found, checked against the state file. */
export type Observed = {
  instance?: Instance;
  /** Every process it started still runs (and is still its own). */
  alive: boolean;
  /** The API and the UI answer. */
  healthy: boolean;
  /** Build ID of the dock binary just built. */
  buildId: string;
};

export type Decision =
  | { action: "reuse" }
  | { action: "start" }
  | { action: "replace"; why: string };

/**
 * Whether devd reuses the running instance: only a live, answering one
 * that runs this worktree's current binary. A dead one, or one running a
 * dock since rebuilt, is replaced by a fresh one.
 */
export function decide(o: Observed): Decision {
  if (!o.instance) return { action: "start" };
  if (o.instance.repo !== repo) {
    return { action: "replace", why: "it belongs to another checkout" };
  }
  if (!o.alive) return { action: "replace", why: "it stopped" };
  if (!o.healthy) return { action: "replace", why: "it stopped answering" };
  if (o.instance.buildId !== o.buildId) {
    return { action: "replace", why: "dock was rebuilt" };
  }
  return { action: "reuse" };
}

/**
 * The temp dir's real path, for a Dock's directories. Checked before
 * anything is made: Vite serves web/, and what a Dock keeps (a token, a
 * password, its data) under it, or linked into it, would be served too.
 */
export function tempRoot() {
  const parent = realpathSync(tmpdir());
  const web = realpathSync(join(repo, "web"));
  if (`${parent}${sep}`.startsWith(`${web}${sep}`)) {
    throw new Error(
      `${tmpdir()} is inside web/, which Vite serves: set TMPDIR elsewhere`,
    );
  }
  return parent;
}

/**
 * devd's directory for this worktree under the temp dir (one instance
 * per checkout and TMPDIR: tools sharing an environment share it), made
 * private to this user: it holds a token, and devd deletes what is in it,
 * so one another account made in a shared temp dir is refused.
 */
export function devdDir() {
  const id = createHash("sha256").update(repo).digest("hex").slice(0, 10);
  const dir = join(tempRoot(), `dock-devd-${id}`);
  try {
    mkdirSync(dir, { mode: 0o700 });
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== "EEXIST") throw e;
  }
  const st = lstatSync(dir);
  const uid = process.getuid?.();
  if (!st.isDirectory() || (uid !== undefined && st.uid !== uid)) {
    throw new Error(`${dir} isn't a directory of yours: remove it`);
  }
  chmodSync(dir, 0o700);
  return dir;
}

const stateFile = (dir: string) => join(dir, "state.json");
export const envFile = (dir: string) => join(dir, "env");

/**
 * The recorded instance, or undefined when none is. An unreadable record
 * throws rather than read as none: up would wipe the dir and down skip
 * the stop while the old processes run on.
 */
export function readInstance(dir: string): Instance | undefined {
  const file = stateFile(dir);
  let text: string;
  try {
    text = readFileSync(file, "utf8");
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw unreadable(file, dir, e);
  }
  let record: unknown;
  try {
    record = JSON.parse(text);
  } catch (e) {
    throw unreadable(file, dir, e);
  }
  if (!isInstance(record)) throw unreadable(file, dir, "not an instance");
  return record;
}

/**
 * Whether a parsed state.json has what devd uses: its strings, and
 * processes it can tell apart from others (a real pid, a marker that
 * isn't empty, since owns matches the command line against it).
 */
function isInstance(x: unknown): x is Instance {
  if (typeof x !== "object" || x === null) return false;
  const i = x as Record<string, unknown>;
  const strings = [
    "repo",
    "dir",
    "api",
    "token",
    "email",
    "password",
    "buildId",
  ];
  return (
    strings.every((k) => typeof i[k] === "string" && i[k] !== "") &&
    // Only devd writes a record, and devd always runs Vite.
    typeof i.ui === "string" &&
    i.ui !== "" &&
    Array.isArray(i.procs) &&
    // Dock and Vite: down stops by these, and one left out would outlive
    // its record.
    i.procs.some((p: Partial<Proc> | null) => p?.name === "dock") &&
    i.procs.some((p: Partial<Proc> | null) => p?.name === "vite") &&
    // One pid per process: a shared one would leave the other unstopped.
    new Set(i.procs.map((p: Partial<Proc> | null) => p?.pid)).size ===
      i.procs.length &&
    i.procs.every((p: unknown) => {
      const { pid, marker } = (p ?? {}) as Partial<Proc>;
      return (
        Number.isInteger(pid) &&
        Number(pid) > 1 &&
        typeof marker === "string" &&
        marker !== ""
      );
    })
  );
}

const unreadable = (file: string, dir: string, e: unknown) => {
  const vite = join(repo, "web/node_modules/vite");
  return new Error(
    `${file} is unreadable (${e instanceof Error ? e.message : e}): stop its dock and vite (ps -ef | grep -F -e ${sq(dir)} -e ${sq(vite)}), then rm -rf ${sq(dir)}`,
  );
};

/** s quoted for a POSIX shell. */
export const sq = (s: string) => `'${s.replaceAll("'", `'\\''`)}'`;

/**
 * The env file to source, always from the recorded instance it is
 * returned with: written on every up, so one an interrupted up left out
 * comes back, and one for an instance up didn't return is never written.
 */
const writeEnv = (dir: string, i: Instance) =>
  writeWhole(envFile(dir), `${envLines(i).join("\n")}\n`);

/** Writes path whole or not at all, so a reader never sees half a record. */
function writeWhole(path: string, text: string) {
  const tmp = `${path}.${process.pid}.tmp`;
  writeFileSync(tmp, text, { mode: 0o600 });
  renameSync(tmp, path);
}

/**
 * Builds dock and dock-demo into binDir and returns dock's build ID. Go
 * skips the work when the binaries are current (a fraction of a second).
 */
export function build(binDir: string, log: (s: string) => void) {
  const dock = join(binDir, "dock");
  if (!existsSync(dock)) log("building dock and dock-demo");
  mkdirSync(binDir, { recursive: true });
  execFileSync(
    "go",
    ["build", "-o", `${binDir}/`, "./cmd/dock", "./cmd/dock-demo"],
    { cwd: repo, stdio: ["ignore", "inherit", "inherit"] },
  );
  // dock-demo's too: it writes the seed, which a reused instance keeps.
  return { buildId: `${buildId(dock)} ${buildId(join(binDir, "dock-demo"))}` };
}

const buildId = (bin: string) =>
  execFileSync("go", ["tool", "buildid", bin], { encoding: "utf8" }).trim();

/** Whether pid is a zombie: exited but unreaped, so signal 0 still finds it. */
function defunct(pid: number) {
  try {
    const stat = execFileSync("ps", ["-p", String(pid), "-o", "stat="], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
    });
    return stat.trim().startsWith("Z");
  } catch (e) {
    // Gone (ps exits 1); anything else can't tell, so stop keeps state.
    if ((e as { status?: number | null }).status === 1) return false;
    throw new Error(`ps -p ${pid}: ${e instanceof Error ? e.message : e}`);
  }
}

/**
 * Whether pid runs and its command line still names marker. ps exits 1
 * for a pid that doesn't exist; anything else (no ps at all) throws, so
 * stop never takes "can't look" for "gone" and drops a live record.
 */
function owns(p: Proc) {
  try {
    // -ww: a narrow COLUMNS mustn't cut the line before the marker.
    const cmd = execFileSync(
      "ps",
      ["-ww", "-p", String(p.pid), "-o", "command="],
      {
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
    return cmd.includes(p.marker);
  } catch (e) {
    if ((e as { status?: number | null }).status === 1) return false;
    throw new Error(`ps -p ${p.pid}: ${e instanceof Error ? e.message : e}`);
  }
}

async function answers(url: string, ms = 3000) {
  try {
    return (await fetch(url, { signal: AbortSignal.timeout(ms) })).ok;
  } catch {
    return false;
  }
}

/** Whether every process an instance recorded still runs as its own. */
export function isAlive(i: Instance) {
  return i.procs.every(owns);
}

/** Looks at devd's state for this worktree, building dock first. */
export async function observe(dir: string, log: (s: string) => void) {
  const { buildId } = build(join(dir, "bin"), log);
  const instance = readInstance(dir);
  const alive = !!instance && isAlive(instance);
  // Owned again after the probes: one may have exited while the other
  // was being asked.
  const healthy =
    alive &&
    (await answers(`${instance.api}/api/v1/health`)) &&
    (!instance.ui || (await answers(instance.ui))) &&
    isAlive(instance);
  return { instance, alive, healthy, buildId } satisfies Observed;
}

/**
 * Makes sure devd runs for this worktree, reusing a healthy instance
 * and replacing a dead or outdated one. Returns it and what happened.
 */
export async function ensure(log: (s: string) => void) {
  return locked(async (dir) => {
    const seen = await observe(dir, log);
    const d = decide(seen);
    if (d.action === "reuse" && seen.instance) {
      writeEnv(dir, seen.instance);
      return { instance: seen.instance, how: "reused" };
    }
    if (seen.instance) await stop(dir, seen.instance);
    if (d.action === "replace") log(`replacing the running one: ${d.why}`);
    const instance = await boot({
      dir,
      persistent: true,
      seed: true,
      vite: true,
      log,
    });
    try {
      writeEnv(dir, instance);
    } catch (e) {
      // Without its env file it isn't usable: stopped, so a failed up
      // leaves nothing behind.
      await stop(dir, instance);
      throw new Error(
        `couldn't write ${envFile(dir)}, so stopped ${instance.api}: ${e instanceof Error ? e.message : e}`,
      );
    }
    return {
      instance,
      how: d.action === "replace" ? "replaced" : "started",
    };
  });
}

/**
 * Stops what an instance started (its process groups, when still its
 * own) and empties dir, keeping the built binaries. dir is the caller's
 * (devdDir), never the state file's.
 */
export async function stop(dir: string, inst: Instance) {
  // Ours: a leader that is still ours, or a group whose leader is gone
  // or a zombie (a group's id isn't reused while any member lives).
  const ours = inst.procs.filter(
    (p) =>
      owns(p) ||
      // Zombie first: one reaped between the two checks then reads gone.
      ((defunct(p.pid) || !running(p.pid)) && running(-p.pid)),
  );
  // By group: a child (Vite's esbuild, say) can outlive its leader.
  const live = (p: Proc) => running(-p.pid);
  for (const p of ours) signal(p.pid, "SIGTERM");
  for (let i = 0; i < 50 && ours.some(live); i++) await sleep(100);
  for (const p of ours.filter(live)) signal(p.pid, "SIGKILL");
  for (let i = 0; i < 20 && ours.some(live); i++) await sleep(100);
  // A group that outlives SIGKILL (we may not signal it) keeps the
  // record, so a later down can still find it.
  const left = ours.filter(live);
  if (left.length > 0) {
    throw new Error(
      `couldn't stop ${left.map((p) => `${p.name} (pid ${p.pid})`).join(", ")}; kept ${stateFile(dir)}`,
    );
  }
  clearDir(dir);
}

/** Empties dir but for bin/ (so the next start needs no fresh build) and the lock. */
function clearDir(dir: string) {
  if (!existsSync(dir)) return;
  for (const f of readdirSync(dir)) {
    if (f !== "bin" && !f.startsWith("lock")) {
      rmSync(join(dir, f), { recursive: true, force: true });
    }
  }
}

function signal(pid: number, sig: NodeJS.Signals) {
  try {
    process.kill(-pid, sig);
  } catch {
    // already gone
  }
}

/**
 * Runs fn holding the worktree's devd lock, so `up`, `down` and --check
 * runs in one worktree never boot or stop at once. The lock is a
 * directory renamed into place with its owner's pid already in it; one
 * whose owner died is taken over.
 */
export async function locked<T>(fn: (dir: string) => Promise<T>): Promise<T> {
  const dir = devdDir();
  const lock = join(dir, "lock");
  const mine = join(dir, `lock.${process.pid}`);
  // Before starting anything: with the guard abandoned, this lock could
  // be taken but never released.
  refuseAbandoned(dir);
  for (let i = 0; ; i++) {
    rmSync(mine, { recursive: true, force: true });
    mkdirSync(mine);
    writeFileSync(join(mine, "pid"), String(process.pid));
    try {
      renameSync(mine, lock);
      break;
    } catch {
      rmSync(mine, { recursive: true, force: true });
      const pid = Number(readOr(join(lock, "pid"), "0"));
      if (pid && !running(pid) && recoverStale(dir, lock)) continue;
      if (i === 0)
        console.log("devd: waiting for another devd in this worktree");
      if (i > 1200) throw new Error(`${lock} is held by ${pid}`);
      await sleep(250);
    }
  }
  // Again once it's ours: a down may have died holding the guard while
  // this waited. Left as is, the lock is a dead owner's on exit.
  refuseAbandoned(dir);
  try {
    return await fn(dir);
  } finally {
    // Under the guard, so a recovery that read this lock's pid can't
    // see it released and drop the next owner's in its place.
    const release = () => {
      if (readOr(join(lock, "pid"), "") === String(process.pid)) {
        dropLock(lock, dir);
      }
    };
    while (!guarded(dir, release)) await sleep(10);
  }
}

/**
 * Removes a dead owner's lock, under the guard (lock.recover). Owners
 * release theirs under it too, so while the guard is held the lock can
 * neither be released nor taken: the pid read and found dead here is
 * still the lock's owner when it is dropped, however long this pauses.
 * False when another process holds the guard.
 */
function recoverStale(dir: string, lock: string) {
  return guarded(dir, () => {
    const pid = Number(readOr(join(lock, "pid"), "0"));
    if (pid && !running(pid)) dropLock(lock, dir);
  });
}

/**
 * Throws when lock.recover was left by a devd that died: only a person
 * removes it (taking it over would race), and until then neither the
 * lock's release nor its recovery can run.
 */
function refuseAbandoned(dir: string) {
  const recover = join(dir, "lock.recover");
  const holder = Number(readOr(join(recover, "pid"), "0"));
  // Read again once found dead: a holder that released and exited
  // between the two reads left no guard, or someone else's.
  if (
    holder &&
    !running(holder) &&
    Number(readOr(join(recover, "pid"), "0")) === holder
  ) {
    throw new Error(
      `${recover} was left by devd ${holder}, which died: remove it and retry`,
    );
  }
}

/**
 * Runs fn holding lock.recover, which recovering a stale lock and
 * releasing one both take. The guard is published like the lock, its
 * pid already inside, and only its holder removes it; one whose holder
 * died (inside a few milliseconds of work) is reported, not taken over,
 * since taking it over would race the same way. False, without running
 * fn, while another process holds it.
 */
function guarded(dir: string, fn: () => void) {
  const recover = join(dir, "lock.recover");
  const mine = join(dir, `lock.recover.${process.pid}`);
  rmSync(mine, { recursive: true, force: true });
  mkdirSync(mine);
  writeFileSync(join(mine, "pid"), String(process.pid));
  try {
    renameSync(mine, recover);
  } catch {
    rmSync(mine, { recursive: true, force: true });
    refuseAbandoned(dir);
    return false;
  }
  try {
    fn();
  } finally {
    dropLock(recover, dir);
  }
  return true;
}

/**
 * Removes a lock by renaming it away first: deleting it in place would
 * leave it an empty directory for a moment, which a waiter's rename
 * could replace and then lose.
 */
function dropLock(lock: string, dir: string) {
  const gone = join(dir, `lock.gone.${process.pid}`);
  rmSync(gone, { recursive: true, force: true });
  renameSync(lock, gone);
  rmSync(gone, { recursive: true, force: true });
}

const readOr = (path: string, fallback: string) => {
  try {
    return readFileSync(path, "utf8");
  } catch {
    return fallback;
  }
};

/** Whether pid runs: only ESRCH says it doesn't (EPERM is someone's live process). */
function running(pid: number) {
  try {
    process.kill(pid, 0);
    return true;
  } catch (e) {
    return (e as NodeJS.ErrnoException).code !== "ESRCH";
  }
}

/**
 * Processes that die with this script: a throwaway instance's, and a
 * devd instance's until its state file is written (so an interrupted
 * boot leaves nothing running that devd doesn't know of).
 */
let owned: ChildProcess[] = [];

/** Kills the processes this script owns now (process.on("exit") safe). */
export function killOwned() {
  for (const child of owned.reverse()) {
    // Also a group whose leader exited but whose members run on.
    if (child.pid && (child.exitCode === null || running(-child.pid))) {
      signal(child.pid, "SIGKILL");
    }
  }
}

/** Waits until url answers 200, failing early with the log's tail when child exits. */
async function waitFor(
  url: string,
  seconds: number,
  child: ChildProcess,
  log: string,
) {
  const deadline = Date.now() + seconds * 1000;
  for (let left = seconds * 1000; left > 0; left = deadline - Date.now()) {
    if (child.exitCode !== null) {
      throw new Error(
        `${url}: exited with ${child.exitCode}\n${readOr(log, "").slice(-3000)}`,
      );
    }
    if (await answers(url, Math.min(3000, left))) return;
    await sleep(Math.min(200, Math.max(0, deadline - Date.now())));
  }
  throw new Error(`${url} didn't answer in ${seconds}s (log: ${log})`);
}

/** The shell lines that point `dock` at an instance (devd env). */
export function envLines(i: Instance) {
  return [
    // A context, or a platform token for another Dock, mustn't ride along.
    "unset DOCK_CONTEXT DOCK_PLATFORM_TOKEN",
    `export DOCK_URL=${i.api}`,
    `export DOCK_TOKEN=${i.token}`,
    `export DOCK_ORG=${seedOrg}`,
    `export PATH=${sq(join(i.dir, "bin"))}:"$PATH"`,
  ];
}

/**
 * n distinct free TCP ports on loopback: every listener stays open until
 * all are chosen, so the OS can't hand out one port twice.
 */
export async function freePorts(n: number): Promise<number[]> {
  const servers = Array.from({ length: n }, () => createServer());
  try {
    return await Promise.all(
      servers.map(
        (srv) =>
          new Promise<number>((ok, no) => {
            srv.on("error", no);
            srv.listen(0, "127.0.0.1", () => {
              const addr = srv.address();
              typeof addr === "object" && addr ? ok(addr.port) : no(addr);
            });
          }),
      ),
    );
  } finally {
    await Promise.all(
      servers.map(
        (srv) =>
          new Promise((done) =>
            srv.listening ? srv.close(done) : done(undefined),
          ),
      ),
    );
  }
}

/** The env every process of an instance gets: no DOCK_* of the caller's, and HOME inside dir. */
function isolatedEnv(dir: string, extra: Record<string, string> = {}) {
  const env: Record<string, string> = {};
  for (const [k, v] of Object.entries(process.env)) {
    if (v !== undefined && !k.startsWith("DOCK_")) env[k] = v;
  }
  const home = join(dir, "home");
  return {
    ...env,
    HOME: home,
    XDG_CONFIG_HOME: join(home, ".config"),
    ...extra,
  };
}

type BootOptions = {
  dir: string;
  /** Outlives this process (devd) instead of dying with it (shots). */
  persistent: boolean;
  seed: boolean;
  vite: boolean;
  log: (s: string) => void;
};

/**
 * Starts a Dock in dir: builds it, writes a config with every listener on
 * a free port (so it never meets `make dev` or another instance),
 * bootstraps the first user, serves, seeds and starts Vite. A throwaway
 * instance's processes are killed by `killNow` on exit.
 */
export async function boot(o: BootOptions): Promise<Instance> {
  const { dir } = o;
  clearDir(dir);
  mkdirSync(join(dir, "home"), { recursive: true });
  mkdirSync(join(dir, "releases"), { recursive: true });
  const bin = join(dir, "bin");
  const { buildId } = build(bin, o.log);

  const [
    api,
    internal,
    pub,
    traffic,
    tunnel,
    ingest,
    stats,
    status,
    storeA,
    storeT,
    otlp,
    registry,
    gateway,
    hooks,
    http,
    https,
    vitePort,
  ] = await freePorts(17);
  const local = (p?: number) => `"127.0.0.1:${p}"`;
  // A TOML string: JSON's escapes (\" \\ \uXXXX) are TOML's too.
  const path = (...parts: string[]) => JSON.stringify(join(...parts));
  // The analytics store must exist as a file for analytics to start; the
  // fake runtime runs its own store in its place.
  writeFileSync(join(dir, "no-store"), "");
  const config = join(dir, "config.toml");
  writeFileSync(
    config,
    `data_dir = ${path(dir, "data")}
listen = ${local(api)}
internal_listen = ${local(internal)}
public_listen = ${local(pub)}
public_ip = "203.0.113.10"
base_domain = "localhost"
[caddy]
admin_socket = ${path(dir, "caddy.sock")}
upstreams_dir = ${path(dir, "upstreams")}
http_port = ${http}
https_port = ${https}
disable_tls = true
traffic_listen = ${local(traffic)}
tunnel_port = ${tunnel}
[analytics]
store_binary = ${path(dir, "no-store")}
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
storage_dir = ${path(dir, "registry")}
config_dir = ${path(dir, "registry-config")}
[hooks]
listen = ${local(hooks)}
[updates]
source = ${path(dir, "releases")}
`,
  );

  const fake = { DOCK_FAKE_RUNTIME: "1" };
  // bootstrap prints the token on stdout and the password on stderr, once.
  const boot = spawnSync(
    join(bin, "dock"),
    ["admin", "bootstrap", "--config", config, "--email", seedEmail],
    { env: isolatedEnv(dir, fake), encoding: "utf8" },
  );
  const token = boot.stdout.trim();
  const password = /with password (\S+) \(shown once\)/.exec(boot.stderr)?.[1];
  if (boot.status !== 0 || !token || !password) {
    throw new Error(`dock admin bootstrap: ${boot.stderr}`);
  }

  const procs: Proc[] = [];
  const children: [string, ChildProcess][] = [];
  const startProc = (
    name: string,
    cmd: string,
    args: string[],
    env: Record<string, string>,
    marker: string,
    cwd = repo,
  ) => {
    const out = openSync(join(dir, `${name}.log`), "a");
    const child = spawn(cmd, args, {
      cwd,
      env,
      detached: true,
      stdio: ["ignore", out, out],
    });
    closeSync(out);
    if (!child.pid) throw new Error(`${name} didn't start`);
    if (o.persistent) child.unref();
    owned.push(child);
    children.push([name, child]);
    procs.push({ name, pid: child.pid, marker });
    return child;
  };

  const serve = async (): Promise<Instance> => {
    const spool = join(dir, "spool.jsonl");
    const dock = startProc(
      "dock",
      join(bin, "dock"),
      ["serve", "--config", config],
      isolatedEnv(dir, {
        ...fake,
        DOCK_FAKE_LOGS: join(repo, "deploy/demo/logs.txt"),
        DOCK_FAKE_FINDINGS: join(repo, "deploy/demo/findings.jsonl"),
        DOCK_FAKE_SPOOL: spool,
        DOCK_FAKE_PENDING_DOMAINS: "blog.example.com",
      }),
      config,
    );
    const apiURL = `http://127.0.0.1:${api}`;
    await waitFor(`${apiURL}/api/v1/health`, 60, dock, join(dir, "dock.log"));

    let ui: string | undefined;
    let viteUp = Promise.resolve();
    if (o.vite) {
      const vite = join(web, "node_modules/vite/bin/vite.js");
      if (!existsSync(vite))
        throw new Error("no Vite: run pnpm install in web/");
      const port = vitePort;
      const child = startProc(
        "vite",
        process.execPath,
        [vite, "--port", String(port), "--strictPort", "--host", "127.0.0.1"],
        isolatedEnv(dir, { HOME: process.env.HOME ?? "", DOCK_API: apiURL }),
        `--port ${port}`,
        web,
      );
      ui = `http://127.0.0.1:${port}`;
      // Seeding and Vite's start overlap.
      viteUp = waitFor(ui, 60, child, join(dir, "vite.log"));
      // Awaited after seeding; failing before then mustn't go unhandled.
      viteUp.catch(() => {});
    }
    if (o.seed) {
      o.log("seeding the demo's projects");
      // Not synchronous: a SIGTERM meanwhile must still reach the exit
      // hook, which stops this and what started before it.
      const seeder = spawn(
        join(bin, "dock-demo"),
        ["-seed", apiURL, "-spool", spool],
        {
          // In the env, not the arguments: ps shows those to everyone.
          env: isolatedEnv(dir, { DOCK_DEMO_PASSWORD: password }),
          stdio: ["ignore", "ignore", "pipe"],
          detached: true,
        },
      );
      owned.push(seeder);
      let stderr = "";
      seeder.stderr?.on("data", (d) => {
        stderr += d;
      });
      const seeded = new Promise<number | null>((ok, no) => {
        seeder.once("error", no);
        seeder.once("close", ok);
      });
      // Vite failing meanwhile ends the wait (and boot) at once; the exit
      // hook stops the seeder with the rest.
      await Promise.race([seeded, viteUp]);
      const code = await seeded;
      owned = owned.filter((c) => c !== seeder);
      if (code !== 0) throw new Error(`dock-demo -seed: ${stderr}`);
    }
    await viteUp;
    // Seeding and Vite can succeed after Dock (or Vite) died: never
    // record a dead instance as up. Asked of ps, not only Node: an exit
    // may not be in exitCode yet (and an unreaped child is a <defunct>
    // to ps).
    for (const [name, child] of children) {
      const proc = procs.find((p) => p.pid === child.pid);
      if (
        child.exitCode !== null ||
        child.signalCode !== null ||
        (proc && !owns(proc))
      ) {
        throw new Error(
          `${name} exited during startup\n${readOr(join(dir, `${name}.log`), "").slice(-3000)}`,
        );
      }
    }

    const instance: Instance = {
      repo,
      dir,
      api: apiURL,
      ui,
      token,
      email: seedEmail,
      password,
      buildId,
      procs,
      started: new Date().toISOString(),
    };
    if (o.persistent) {
      // What down stops by; ensure writes the env file from it.
      writeWhole(stateFile(dir), `${JSON.stringify(instance, null, 2)}\n`);
      // Committed: devd down stops these from now on.
      const ids = new Set(procs.map((p) => p.pid));
      owned = owned.filter((c) => !ids.has(c.pid ?? -1));
    }
    return instance;
  };

  try {
    return await serve();
  } catch (e) {
    // A boot that failed halfway leaves nothing running.
    for (const p of procs) signal(p.pid, "SIGKILL");
    throw e;
  }
}
