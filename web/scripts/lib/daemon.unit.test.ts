// devd's reuse decision: a running instance is reused only when it is
// alive, answers and runs this worktree's current dock. Run by
// `pnpm check:unit`.
import assert from "node:assert/strict";
import {
  mkdirSync,
  mkdtempSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import {
  decide,
  devdDir,
  envFile,
  expired,
  type Instance,
  readInstance,
  repo,
} from "./daemon.ts";

const instance: Instance = {
  repo,
  dir: "/tmp/dock-devd-x",
  api: "http://127.0.0.1:1",
  ui: "http://127.0.0.1:2",
  token: "dock_x",
  email: "ada@acme.example",
  password: "pw",
  buildId: "a/b",
  procs: [
    { name: "dock", pid: 4242, marker: "config.toml" },
    { name: "vite", pid: 4243, marker: "--port 2" },
  ],
  started: "2026-12-06T00:00:00Z",
};
const ok = { instance, alive: true, healthy: true, buildId: "a/b" };

test("devd reuses a healthy instance of the current dock", () => {
  assert.deepEqual(decide(ok), { action: "reuse" });
});

test("devd starts one when none ran", () => {
  assert.deepEqual(decide({ ...ok, instance: undefined, alive: false }), {
    action: "start",
  });
});

test("devd replaces a dead, silent, outdated or foreign instance", () => {
  const why = (o: Partial<typeof ok>) => {
    const d = decide({ ...ok, ...o });
    return d.action === "replace" ? d.why : d.action;
  };
  assert.equal(why({ alive: false, healthy: false }), "it stopped");
  assert.equal(why({ healthy: false }), "it stopped answering");
  assert.equal(why({ buildId: "c/d" }), "dock was rebuilt");
  assert.equal(
    why({ instance: { ...instance, repo: "/elsewhere" } }),
    "it belongs to another checkout",
  );
});

test("no record reads as none, a broken one refuses to", () => {
  const dir = mkdtempSync(join(tmpdir(), "devd-test-"));
  try {
    assert.equal(readInstance(dir), undefined);
    writeFileSync(join(dir, "state.json"), '{"api": ');
    assert.throws(() => readInstance(dir), /state.json is unreadable/);
    const broken = [
      null,
      { ...instance, procs: [] },
      // Dock or Vite left out: down would stop the other and leave it.
      { ...instance, procs: instance.procs.slice(1) },
      { ...instance, procs: instance.procs.slice(0, 1) },
      // Dock and Vite sharing a pid.
      {
        ...instance,
        procs: instance.procs.map((p) => ({ ...p, pid: 4242 })),
      },
      // No UI and no Vite: devd always runs one.
      { ...instance, ui: undefined, procs: instance.procs.slice(0, 1) },
      { ...instance, dir: undefined },
      // The valid record with only Dock's pid or marker broken.
      ...[{ marker: "" }, { marker: 1 }, { pid: -7 }, { pid: 1 }].map(
        (bad) => ({
          ...instance,
          procs: [{ ...instance.procs[0], ...bad }, instance.procs[1]],
        }),
      ),
    ];
    for (const record of broken) {
      writeFileSync(join(dir, "state.json"), JSON.stringify(record));
      assert.throws(() => readInstance(dir), /not an instance/);
    }
    writeFileSync(join(dir, "state.json"), JSON.stringify(instance));
    assert.deepEqual(readInstance(dir), instance);
  } finally {
    rmSync(dir, { recursive: true });
  }
});

test("a Dock expires unused for six hours, or once its checkout is gone", () => {
  const dir = mkdtempSync(join(tmpdir(), "devd-test-"));
  const record = (i: Instance) =>
    writeFileSync(join(dir, "state.json"), JSON.stringify(i));
  const later = (hours: number) => Date.now() + hours * 60 * 60 * 1000;
  try {
    assert.equal(expired(dir, later(7)), false, "nothing there");
    mkdirSync(join(dir, "bin"));
    assert.equal(expired(dir), false, "stopped just now");
    assert.equal(expired(dir, later(7)), true, "stopped, binaries left");
    writeFileSync(envFile(dir), "");
    record(instance);
    assert.equal(expired(dir, later(5)), false, "in use");
    assert.equal(expired(dir, later(7)), true, "idle");
    record({ ...instance, repo: join(dir, "gone") });
    assert.equal(expired(dir), true, "checkout gone");
  } finally {
    rmSync(dir, { recursive: true });
  }
});

test("devd refuses a temp dir that is web/ or under it, through a link too", () => {
  const dir = mkdtempSync(join(tmpdir(), "devd-test-"));
  const tmp = process.env.TMPDIR;
  try {
    symlinkSync(join(repo, "web"), join(dir, "web"));
    for (const t of [
      join(repo, "web"),
      join(dir, "web"),
      join(dir, "web/src"),
    ]) {
      process.env.TMPDIR = t;
      assert.throws(() => devdDir(), /inside web\//);
    }
  } finally {
    if (tmp === undefined) delete process.env.TMPDIR;
    else process.env.TMPDIR = tmp;
    rmSync(dir, { recursive: true });
  }
});
