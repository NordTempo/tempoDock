import assert from "node:assert/strict";
import { test } from "node:test";
import { clock, deployCard, type Watch } from "./deploy.ts";
import { summarize } from "./summary.ts";

const palette = {
  ok: "ok",
  warn: "warn",
  fail: "fail",
  info: "info",
  off: "off",
  page: "page",
  fg: "fg",
  sec: "sec",
  mut: "mut",
  dim: "dim",
  track: "track",
};
const now = new Date(Date.UTC(2026, 11, 9, 9, 41));
const ago = (min: number) =>
  new Date(now.getTime() - min * 60_000).toISOString();
const alert = (kind: string, title: string, min = 5) => ({
  kind,
  severity: "warning" as const,
  updated_at: ago(min),
  title,
  project: "shop",
  environment: "production",
});
const healthy = {
  service: {
    status: { state: "running" as const, health: "healthy" as const },
  },
  active_release: { number: 3 },
};

test("a quiet day says nothing needs you and counts live services", () => {
  const got = summarize(
    {
      accounts: 1,
      servers: 1,
      alerts: [],
      unreachable: 0,
      services: [healthy, healthy],
      now,
    },
    palette,
  );
  assert.equal(got.label, "Nothing needs you");
  assert.equal(got.line, "2 services live");
  assert.equal(got.count, undefined);
  assert.deepEqual(got.rows, []);
});

test("an unreachable server is never called a quiet day", () => {
  const got = summarize(
    { accounts: 2, servers: 2, alerts: [], unreachable: 1, now },
    palette,
  );
  assert.equal(got.label, "Can't reach 1 server");
  assert.equal(got.servers, "2 servers");
});

test("users hurt lead the count; the rows keep the Inbox's order", () => {
  const got = summarize(
    {
      accounts: 1,
      servers: 1,
      alerts: [
        alert("disk", "Disk 86%"),
        alert("uptime_down", "checkout down", 14),
        alert("error_spike", "web: 5xx at 4.1%", 12),
        alert("access_request", "Ada's agent: set 2 variables", 1),
        alert("memory", "Memory 91%"),
      ],
      unreachable: 0,
      now,
    },
    palette,
  );
  assert.equal(got.count, 2);
  assert.equal(got.label, "hurting users");
  assert.equal(got.line, "web: 5xx at 4.1% · shop · production");
  assert.deepEqual(got.aside, { text: "1 waiting on you", color: "info" });
  assert.deepEqual(
    got.rows.map((r) => [r.title, r.age]),
    [
      ["Ada's agent: set 2 variables", "1m"],
      ["web: 5xx at 4.1%", "12m"],
      ["checkout down", "14m"],
    ],
  );
  assert.equal(got.more, 2);
});

test("signed out, the widgets ask for a sign-in", () => {
  const got = summarize(
    { accounts: 0, servers: 0, alerts: [], unreachable: 0, now },
    palette,
  );
  assert.equal(got.label, "Sign in to Dock");
  assert.deepEqual(got.rows, []);
});

const watch: Watch = {
  account: "dock.example.com~acme",
  project: "homepage",
  environment: "production",
  service: "web",
  release: 33,
};
const release = (
  number: number,
  status: Parameters<typeof deployCard>[1][number]["status"],
  extra: { finished_at?: string; error?: string } = {},
) => ({ number, status, created_at: ago(3), ...extra });

test("a running release fills the steps up to where it is", () => {
  const got = deployCard(
    watch,
    [release(33, "health_checking"), release(32, "active")],
    undefined,
    palette,
    now.getTime(),
  );
  assert.equal(got.phase, "running");
  assert.equal(got.status, "health checking");
  assert.deepEqual(got.bars, ["ok", "ok", "warn", "track"]);
  assert.equal(got.serving, 32);
  assert.equal(got.elapsed, "3:00");
});

test("a failure marks the step it was at and says what still serves", () => {
  const before = deployCard(
    watch,
    [release(33, "health_checking"), release(32, "active")],
    undefined,
    palette,
    now.getTime(),
  );
  const got = deployCard(
    watch,
    [
      release(33, "failed", {
        finished_at: ago(1),
        error: "health check /healthz answered 502\nmore",
      }),
      release(32, "active"),
    ],
    before,
    palette,
    now.getTime(),
  );
  assert.equal(got.phase, "failed");
  assert.deepEqual(got.bars, ["ok", "ok", "fail", "track"]);
  assert.deepEqual(got.lines, [
    "health check /healthz answered 502",
    "Release 32 still serves",
  ]);
  assert.equal(got.elapsed, "2:00");
});

test("live says what it replaced, from before the old release was superseded", () => {
  const before = deployCard(
    watch,
    [release(33, "starting"), release(32, "active")],
    undefined,
    palette,
    now.getTime(),
  );
  const got = deployCard(
    watch,
    [release(33, "active", { finished_at: ago(0) }), release(32, "superseded")],
    before,
    palette,
    now.getTime(),
  );
  assert.equal(got.phase, "live");
  assert.deepEqual(got.bars, ["ok", "ok", "ok", "ok"]);
  assert.deepEqual(got.lines, ["Live in 3:00, replaced release 32"]);
});

test("a release pushed out of the list has stopped", () => {
  const got = deployCard(watch, [release(40, "active")], undefined, palette, 0);
  assert.equal(got.phase, "stopped");
});

test("clock counts minutes, then hours", () => {
  assert.equal(clock(42_000), "0:42");
  assert.equal(clock(3_729_000), "1:02:09");
});
