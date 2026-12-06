/**
 * devd: one seeded Dock on the fake runtime per worktree, kept running
 * between commands (lib/daemon.ts). Run through scripts/dev/devd:
 *
 *   scripts/dev/devd up       # start, or reuse the healthy one; prints env
 *   scripts/dev/devd env      # the export lines of the running one
 *   scripts/dev/devd status
 *   scripts/dev/devd down     # stops only what devd started
 */
import { join } from "node:path";
import {
  decide,
  devdDir,
  ensure,
  envFile,
  envLines,
  type Instance,
  isAlive,
  killOwned,
  locked,
  observe,
  readInstance,
  sq,
  stop,
} from "./lib/daemon.ts";

const usage = `scripts/dev/devd up|env|status|down

A seeded Dock on the fake runtime for this worktree: dock serve on free
ports with its own data dir and HOME (never your dock contexts), the
public demo's projects (org acme, project shop, user ada@acme.example),
and Vite serving web/src. No Docker.

  up      start it, or reuse the running one when it is healthy and runs
          the current dock (rebuilt when Go code changed); prints the
          export lines, the env file to source and the UI's URL
  env     the export lines: e=$(scripts/dev/devd env) && eval "$e"
  status  whether it runs; exit 1 when it doesn't
  down    stop what devd started and remove its data

node web/scripts/shots.ts --check <route> uses it too.`;

const log = (s: string) => console.log(`# devd: ${s}`);

/** What a person or agent needs to use an instance, as shell comments and exports. */
function describe(i: Instance, how: string) {
  const dock = join(i.dir, "bin", "dock");
  console.log(envLines(i).join("\n"));
  console.log(`# devd: ${how} ${i.api}; source ${sq(envFile(i.dir))}`);
  console.log(`# dock: ${dock} (on PATH after sourcing)`);
  if (i.ui)
    console.log(`# ui: ${i.ui} (sign in as ${i.email} / ${i.password})`);
}

// An interrupted `up` stops what it started before devd recorded it.
process.on("exit", killOwned);
for (const sig of ["SIGINT", "SIGTERM"] as const) {
  process.on(sig, () => process.exit(130));
}

try {
  switch (process.argv[2]) {
    case "up": {
      const { instance, how } = await ensure(log);
      describe(instance, how);
      break;
    }
    case "env": {
      const i = readInstance(devdDir());
      if (!i) throw new Error("not running: scripts/dev/devd up");
      // A record left by a Dock that exited without `down` would point
      // the shell at nothing.
      if (!isAlive(i)) throw new Error("stopped: scripts/dev/devd up");
      console.log(envLines(i).join("\n"));
      break;
    }
    case "status": {
      // Locked: observe builds into the bin/ that a starting `up` runs from.
      const seen = await locked((dir) => observe(dir, log));
      const d = decide(seen);
      if (!seen.instance) {
        console.log("devd: not running");
        process.exit(1);
      }
      if (d.action === "replace") {
        console.log(`devd: ${seen.instance.api} needs replacing: ${d.why}`);
        process.exit(1);
      }
      console.log(
        `devd: up ${seen.instance.api}, ui ${seen.instance.ui}, since ${seen.instance.started}`,
      );
      break;
    }
    case "down":
      await locked(async (dir) => {
        const i = readInstance(dir);
        if (!i) return console.log("devd: not running");
        await stop(dir, i);
        console.log(`devd: stopped ${i.api}`);
      });
      break;
    case "-h":
    case "--help":
    case "help":
      console.log(usage);
      break;
    default:
      console.error(usage);
      process.exit(2);
  }
} catch (e) {
  console.error(`devd: ${e instanceof Error ? e.message : e}`);
  process.exit(1);
}
