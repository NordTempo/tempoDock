import assert from "node:assert/strict";
import { test } from "node:test";
import type { PersistedClient } from "@tanstack/react-query-persist-client";
import type { Account } from "../api/accounts.ts";
import { deserialize, persisted, serialize } from "./persist.ts";

const account = (org: string): Account => ({
  key: `dock.test~${org}`,
  server: "https://dock.test",
  org,
  user: "ada@acme.example",
  operator: false,
  token: `dock_secret_${org}`,
});

const query = (account: Account) => ({
  queryKey: ["alerts", account.key],
  queryHash: `["alerts","${account.key}"]`,
  state: { data: [{ id: 1, title: "down", account }] },
});

const cache = (...accounts: Account[]) =>
  ({
    timestamp: 1,
    buster: "",
    clientState: { queries: accounts.map(query), mutations: [] },
  }) as unknown as PersistedClient;

test("no token reaches the disk, and accounts come back linked", () => {
  const acme = account("acme");
  const text = serialize(cache(acme));
  assert.ok(!text.includes(acme.token));
  const [q] = deserialize(text, [acme]).clientState.queries;
  assert.deepEqual(q?.state.data, [{ id: 1, title: "down", account: acme }]);
});

test("a signed-out account's data is dropped on restore", () => {
  const acme = account("acme");
  const text = serialize(cache(acme, account("gone")));
  const keys = deserialize(text, [acme]).clientState.queries.map(
    (q) => q.queryKey[1],
  );
  assert.deepEqual(keys, [acme.key]);
});

test("data is kept after a failed refresh, the account list never", () => {
  const failed = { status: "error", data: [] };
  assert.equal(
    persisted({ queryKey: ["alerts", "k"], state: failed } as never),
    true,
  );
  assert.equal(
    persisted({ queryKey: ["accounts"], state: failed } as never),
    false,
  );
  const empty = { status: "error", data: undefined };
  assert.equal(
    persisted({ queryKey: ["alerts", "k"], state: empty } as never),
    false,
  );
});
