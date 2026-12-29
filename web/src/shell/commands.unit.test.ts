import assert from "node:assert/strict";
import { test } from "node:test";
import { appModules } from "../../scripts/lib/appModules.ts";
import type { Command } from "./commands.ts";

const load = await appModules();
const { matchCommands } = await load<typeof import("./commands.ts")>(
  "/src/shell/commands.ts",
);
const { tabsFor } = await load<typeof import("../features/service/tabs.ts")>(
  "/src/features/service/tabs.ts",
);
const { viewsFor } = await load<typeof import("../features/monitor/views.ts")>(
  "/src/features/monitor/views.ts",
);

type Shape = Parameters<typeof tabsFor>[0] & Parameters<typeof viewsFor>[0];
const app = {
  service: { image: "nginx", stateful: false },
  domains: [],
} as unknown as Shape;
const db = {
  service: { data_engine: "postgres", image: "postgres:17", stateful: true },
  domains: [{ hostname: "db.example.com" }],
} as unknown as Shape;

test("a service has the tabs and Monitor views that fit it", () => {
  const has = (view: Shape): string[] =>
    [...tabsFor(view), ...viewsFor(view)].map((t) => t.label);
  for (const label of ["Variables", "Run", "Outgoing", "Traces"])
    assert.ok(has(app).includes(label), label);
  for (const label of ["Data", "Requests"])
    assert.ok(!has(app).includes(label), label);
  for (const label of ["Data", "Settings", "Errors"])
    assert.ok(has(db).includes(label), label);
});

const command = (
  id: string,
  group: Command["group"],
  label: string,
  cli: string,
): Command => ({ id, group, label, cli, weight: 0, run: () => {} });
const commands = [
  command("logs", "Go to", "Logs · api production", "G L"),
  command("deploy", "Actions", "Deploy api production", "dock deploy -s api"),
  command("members", "Go to", "Members", "dock org members"),
  {
    ...command("domains", "Settings", "Domains · api production", ""),
    keywords: "settings domain hostname dns",
  },
];
const ids = (query: string) =>
  matchCommands(commands, query).map((m) => m.command.id);

test("commands match on the words in their label, CLI text and keywords", () => {
  assert.deepEqual(ids("logs api"), ["logs"]);
  assert.deepEqual(ids("dock deploy"), ["deploy"]);
  assert.deepEqual(ids("members"), ["members"]);
  assert.deepEqual(ids("dns"), ["domains"]);
});

test("settings sections aren't listed before something is typed", () => {
  assert.ok(!ids("").includes("domains"));
});
