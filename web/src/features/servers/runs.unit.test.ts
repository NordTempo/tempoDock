import assert from "node:assert/strict";
import { test } from "node:test";
import type { Server } from "../../data/types.ts";
import { onlyHere, runsOnServer } from "./runs.ts";

const server = (id: number, ...envs: string[]) =>
  ({
    id,
    status: "online",
    org_environments: envs.map((e) => {
      const [org = "", name = "", still] = e.split(" ");
      return { org, org_name: org, name, listed: !still, projects: [] };
    }),
  }) as unknown as Server;

test("a server says what each organization runs on it", () => {
  const s = server(
    1,
    "Acme production",
    "Acme previews",
    "Tools staging still",
  );
  assert.deepEqual(runsOnServer(s), [
    { slug: "Acme", org: "Acme", names: "production, PR previews" },
  ]);
});

test("what only one server runs is named before it goes", () => {
  const a = server(1, "Acme production", "Acme staging", "Tools production");
  const all = [a, server(2, "Acme production", "Tools production still")];
  assert.deepEqual(onlyHere(a, all), ["Acme's staging", "Tools's production"]);
  assert.deepEqual(
    onlyHere(a, all, (org) => org === "Tools"),
    ["Tools's production"],
  );
  const gone = { ...server(2, "Acme staging"), status: "revoked" as const };
  assert.equal(onlyHere(a, [a, gone])[0], "Acme's production, staging");
});
