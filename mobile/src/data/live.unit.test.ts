import assert from "node:assert/strict";
import { registerHooks } from "node:module";
import { afterEach, beforeEach, mock, test } from "node:test";
import { QueryObserver } from "@tanstack/react-query";
import type { Account } from "../api/accounts.ts";
import { AppState, newPhone, type Phone } from "./live.fake.ts";

registerHooks({
  resolve: (specifier, context, next) =>
    context.parentURL?.endsWith("/data/live.ts") && !specifier.startsWith(".")
      ? next("./live.fake.ts", context)
      : next(specifier, context),
});
const { useLive } = await import("./live.ts");

const account = (org: string): Account => ({
  key: `${org}.test~${org}`,
  server: `https://${org}.test`,
  org,
  user: "ada@acme.example",
  operator: false,
  token: `dock_secret_${org}`,
});
const acme = account("acme");

// What the open Inbox asks a server with 27 projects for: alerts, resolved,
// queue, deploys, and the projects with an overview of each.
const perRefresh = 32;
const hour = 3_600_000;

let phone: Phone;
beforeEach(() => {
  mock.timers.enable({ apis: ["setTimeout", "Date"], now: hour });
  phone = newPhone();
});
afterEach(() => {
  phone.unmount();
  phone.client.clear();
  mock.timers.reset();
});

async function pass(ms: number) {
  for (let at = 0; at < ms; at += 5) {
    mock.timers.tick(5);
    await new Promise((done) => setImmediate(done));
    const { open } = phone;
    assert.equal(new Set(open).size, open.length, "two streams to a server");
    if (AppState.currentState !== "active") assert.deepEqual(open, []);
  }
}

/** Shows an account's Inbox, `age` ms old, and counts its requests. */
function inbox({ key }: Account, age = 0) {
  const seen = { requests: 0 };
  const answer = () => {
    seen.requests++;
    return new Promise((done) => setTimeout(done, 2 * phone.rtt, "fresh"));
  };
  const show = (name: string, queryFn: () => Promise<unknown>) => {
    const queryKey = [name, key];
    const updatedAt = Date.now() - age;
    phone.client.setQueryData(queryKey, "old", { updatedAt });
    new QueryObserver(phone.client, { queryKey, queryFn }).subscribe(() => {});
  };
  for (const name of ["alerts", "resolved", "queue", "deploys"])
    show(name, answer);
  show("overviews", async () => {
    await answer();
    return Promise.all(Array.from({ length: 27 }, answer));
  });
  return seen;
}

/** An app in front, open for a while with nothing left to fetch. */
async function settled(...accounts: Account[]) {
  const inboxes = accounts.map((a) => inbox(a));
  useLive(accounts);
  await pass(15_000);
  for (const seen of inboxes) seen.requests = 0;
  phone.streams = 0;
  return inboxes;
}

async function away(ms: number) {
  phone.go("background");
  await pass(ms);
  phone.go("active");
}

test("coming back refetches as soon as the stream connects", async () => {
  const [seen] = await settled(acme);
  await away(15_000);
  await pass(3 * phone.rtt - 5);
  assert.equal(seen?.requests, 0);
  await pass(10);
  assert.equal(seen?.requests, 5);
  await pass(5000);
  assert.equal(seen?.requests, perRefresh);
});

test("a slow connect doesn't make a quick return a long one", async () => {
  phone.rtt = 300;
  const [seen] = await settled(acme);
  await away(9500);
  await pass(3 * phone.rtt + 500);
  assert.equal(seen?.requests, 0);
  await pass(5000);
  assert.equal(seen?.requests, perRefresh);
});

test("a connect during a fetch waits its second, then refetches", async () => {
  const seen = inbox(acme, hour);
  useLive([acme]);
  await pass(3 * phone.rtt + 10);
  assert.equal(phone.client.isFetching(), 1);
  await pass(900);
  assert.equal(seen.requests, perRefresh);
  await pass(5000);
  assert.equal(seen.requests, 2 * perRefresh);
});

test("events during a refetch give exactly one more", async () => {
  const [seen] = await settled(acme);
  await away(15_000);
  await pass(3 * phone.rtt + 20);
  assert.equal(phone.client.isFetching(), 5);
  for (const event of ["alert", "release", "alert"]) phone.emit(event);
  await pass(5000);
  assert.equal(seen?.requests, 2 * perRefresh);
});

test("a server's restart costs one refresh, with the events after it", async () => {
  const [seen] = await settled(acme);
  phone.end();
  await pass(2000 + 3 * phone.rtt + 300);
  assert.deepEqual(phone.open, [acme.server]);
  assert.equal(seen?.requests, 0);
  phone.emit("alert");
  await pass(5000);
  assert.equal(seen?.requests, perRefresh);
});

test("back online, the app being active again reconnects at once", async () => {
  const [seen] = await settled(acme);
  phone.online = false;
  phone.end();
  await pass(40_000);
  phone.go("inactive");
  phone.online = true;
  phone.go("active");
  await pass(3 * phone.rtt + 1010);
  assert.equal(seen?.requests, 5);
});

test("still offline when active again, it retries within seconds", async () => {
  const [seen] = await settled(acme);
  phone.online = false;
  phone.end();
  await pass(40_000);
  phone.go("inactive");
  phone.go("active");
  await pass(1000);
  phone.online = true;
  await pass(1000 + 6 * phone.rtt + 1010);
  assert.equal(seen?.requests, 5);
});

test("a refused stream is tried once each time the app is active", async () => {
  const [seen] = await settled(acme);
  phone.status = 401;
  phone.end();
  await pass(60_000);
  assert.equal(phone.streams, 1);
  for (let i = 0; i < 10; i++) {
    phone.go("inactive");
    await pass(300);
    phone.go("active");
    await pass(300);
  }
  assert.equal(phone.streams, 11);
  assert.equal(seen?.requests, 0);
  phone.status = 200;
  phone.go("inactive");
  phone.go("active");
  await pass(5000);
  assert.deepEqual(phone.open, [acme.server]);
  assert.equal(seen?.requests, perRefresh);
});

test("launched in the background, it connects once in front", async () => {
  AppState.currentState = "background";
  const seen = inbox(acme);
  useLive([acme]);
  await pass(5000);
  assert.equal(phone.streams, 0);
  phone.go("active");
  await pass(5000);
  assert.equal(phone.streams, 1);
  assert.deepEqual(phone.open, [acme.server]);
  assert.ok(seen.requests >= perRefresh);
});

test("only events that change what the app shows refetch", async () => {
  const [seen] = await settled(acme);
  for (const event of ["usage", "build_log", "release_event"])
    phone.emit(event);
  await pass(5000);
  assert.equal(seen?.requests, 0);
  phone.emit("release");
  await pass(5000);
  assert.equal(seen?.requests, perRefresh);
});

test("nothing is refetched once the app left or the hook stopped", async () => {
  const [seen] = await settled(acme);
  phone.emit("alert");
  await pass(500);
  phone.go("background");
  await pass(5000);
  assert.equal(seen?.requests, 0);
  phone.go("active");
  await pass(3 * phone.rtt + 500);
  phone.unmount();
  await pass(5000);
  assert.equal(seen?.requests, 0);
});

test("passing through inactive on the way back still refetches at once", async () => {
  const [seen] = await settled(acme);
  phone.go("inactive");
  phone.go("background");
  await pass(15_000);
  phone.go("inactive");
  await pass(300);
  phone.go("active");
  await pass(3 * phone.rtt + 5);
  assert.equal(seen?.requests, 5);
});

for (const rtt of [60, 300]) {
  for (const state of ["background", "inactive"] as const) {
    test(`ten quick returns from ${state} refetch once on a ${rtt} ms link`, async () => {
      phone.rtt = rtt;
      const [seen] = await settled(acme);
      for (let i = 0; i < 10; i++) {
        phone.go(state);
        await pass(300);
        phone.go("active");
        await pass(3 * rtt + 100);
      }
      await pass(10_000);
      assert.equal(phone.streams, 10);
      assert.equal(seen?.requests, perRefresh);
    });
  }

  test(`after an hour away they refetch twice on a ${rtt} ms link`, async () => {
    phone.rtt = rtt;
    const [seen] = await settled(acme);
    phone.go("background");
    mock.timers.setTime(Date.now() + hour);
    phone.go("active");
    await pass(8 * rtt);
    for (let i = 0; i < 9; i++) {
      await away(300);
      await pass(3 * rtt + 100);
    }
    await pass(10_000);
    assert.equal(seen?.requests, 2 * perRefresh);
  });
}

test("an account's events refetch only its own queries", async () => {
  const other = account("other");
  const [mine, theirs] = await settled(acme, other);
  phone.emit("alert", acme.server);
  await pass(5000);
  assert.deepEqual([mine?.requests, theirs?.requests], [perRefresh, 0]);
});

test("one account still fetching doesn't hold back another", async () => {
  const other = account("other");
  const [mine] = await settled(acme, other);
  phone.go("background");
  await pass(15_000);
  void phone.client.prefetchQuery({
    queryKey: ["slow", other.key],
    queryFn: () => new Promise((done) => setTimeout(done, 800, "fresh")),
  });
  phone.go("active");
  await pass(3 * phone.rtt + 10);
  assert.equal(mine?.requests, 5);
});
