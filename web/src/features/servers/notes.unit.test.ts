import assert from "node:assert/strict";
import { test } from "node:test";
import type { Server } from "../../data/types.ts";
import { environmentsHere, needsLook, serverNotes } from "./notes.ts";

const hour = 3_600_000;
const at = (ms: number) => new Date(Date.now() + ms).toISOString();
const env = (org: string, listed = true, projects = ["web"]) => ({
  org,
  org_name: org,
  name: "production",
  listed,
  projects,
});
const server = (over: Partial<Server> = {}) =>
  ({
    name: "a",
    status: "online",
    version: "v0.86.0",
    all_orgs: true,
    environments: 3,
    org_environments: [env("acme"), env("tools")],
    ...over,
  }) as Server;
const says = (over: Partial<Server>, full = false, alone = false) => {
  const notes = serverNotes(server(over), {
    controlPlane: "v0.86.0",
    full,
    alone,
  });
  return [
    needsLook(notes),
    ...notes.map((n) => [n.says, n.next].filter(Boolean).join(" ")),
  ];
};

test("a server says what is wrong with it, and only then moves up", () => {
  assert.deepEqual(says({}), [false]);
  assert.deepEqual(says({ status: "revoked", version: "v0.1.0" }), [false]);
  assert.deepEqual(says({}, false, true), [
    false,
    "Runs the control plane and every app. Add a second server to spread the load.",
  ]);
  assert.deepEqual(says({ version: "v0.86.0-nightly.2" }), [
    false,
    "Runs dock v0.86.0-nightly.2.",
  ]);
  assert.deepEqual(says({ version: "v0.84.1" }, true), [
    true,
    "Nearly out of memory. Services may be killed. Move something off it, or add a server.",
    "Runs dock v0.84.1. Upgrade it to match the rest.",
  ]);
  const usage = {
    memory_total_bytes: 16 * 2 ** 30,
    memory_used_bytes: 15.5 * 2 ** 30,
  };
  assert.deepEqual(says({ usage: usage as Server["usage"] }, true), [
    true,
    "512M of memory left. Services may be killed. Move something off it, or add a server.",
  ]);
  assert.deepEqual(says({ status: "incompatible", version: "v0.79.2" }), [
    true,
    "Dock v0.79.2 is too old to deploy to. Upgrade it there.",
  ]);
  assert.deepEqual(says({ status: "offline", last_seen_at: at(-2 * hour) }), [
    true,
    "Offline, last seen 2h ago. Its 3 environments keep running but can't be deployed.",
  ]);
  assert.deepEqual(
    says({ status: "offline", last_seen_at: at(0), environments: 1 }),
    [
      true,
      "Offline, last seen just now. Its 1 environment keeps running but can't be deployed.",
    ],
  );
  assert.deepEqual(says({ status: "offline", environments: 0 }), [
    true,
    "Offline, never connected. Nothing is placed here; it is safe to remove.",
  ]);
  assert.deepEqual(says({ status: "joining", join_expires_at: at(3000) }), [
    true,
    "Joining. The token expires now.",
  ]);
  assert.deepEqual(says({ status: "joining", join_expires_at: at(-hour) }), [
    true,
    "Joining. The token expired. Remove it and add it again.",
  ]);
});

test("the list counts what runs on a server, and says why nothing new does", () => {
  const here = (over: Partial<Server>) => {
    const { count, orgs, note } = environmentsHere(server(over));
    return [count, orgs, note].filter(Boolean).join(", ");
  };
  assert.equal(here({}), "3, 2 organizations");
  assert.equal(
    here({ org_environments: [env("acme", false)] }),
    "3, nothing new goes here",
  );
  assert.equal(
    here({ environments: 0, org_environments: [env("acme", true, [])] }),
    "none",
  );
  assert.equal(here({ environments: 0, org_environments: [] }), "none yet");
  assert.equal(
    here({ environments: 0, all_orgs: false, orgs: [] }),
    "closed to every organization",
  );
  assert.equal(
    here({ status: "revoked", revoked_at: at(-50 * hour) }),
    "3, revoked 2d ago",
  );
  assert.equal(here({ status: "joining", environments: 0 }), "");
});
