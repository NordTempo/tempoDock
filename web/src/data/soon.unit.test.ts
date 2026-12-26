import assert from "node:assert/strict";
import { test } from "node:test";
import { setImmediate } from "node:timers/promises";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { oneAtATime, patchLive, readAfterGap, readAnew, soon } from "./soon.ts";

test("the first call reads at once, a burst after it once more", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let reads = 0;
  const event = () => soon("burst", async () => reads++);
  event();
  assert.equal(reads, 1);
  for (let i = 0; i < 50; i++) event();
  assert.equal(reads, 1);
  t.mock.timers.tick(1000);
  await setImmediate();
  assert.equal(reads, 2);
  t.mock.timers.tick(1000);
  await setImmediate();
  assert.equal(reads, 2);
  event();
  assert.equal(reads, 3);
});

test("a read slower than the spacing ends before the next one starts", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const ends: (() => void)[] = [];
  const event = () =>
    soon("slow", () => new Promise<void>((_, fail) => ends.push(fail)));
  event();
  event();
  t.mock.timers.tick(5000);
  await setImmediate();
  assert.equal(ends.length, 1);
  ends[0]?.();
  await setImmediate();
  assert.equal(ends.length, 2);
});

test("a hung read holds the next one back for 10 seconds at most", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let reads = 0;
  const event = () => soon("hung", () => new Promise(() => reads++));
  event();
  event();
  t.mock.timers.tick(9_999);
  await setImmediate();
  assert.equal(reads, 1);
  t.mock.timers.tick(1);
  await setImmediate();
  assert.equal(reads, 2);
});

test("ids don't wait for each other", () => {
  const read: string[] = [];
  for (const id of ["a", "b"]) soon(id, async () => read.push(id));
  assert.deepEqual(read, ["a", "b"]);
});

test("a first load in flight is read again, for what came during it", async () => {
  const client = new QueryClient();
  let state = "building";
  let answered = () => {};
  const first = new Promise<void>((done) => {
    answered = done;
  });
  const queryKey = ["overview"];
  const stop = new QueryObserver(client, {
    queryKey,
    queryFn: async () => {
      const answer = state;
      await first;
      return answer;
    },
  }).subscribe(() => {});
  state = "active";
  const read = readAnew(client, { queryKey, predicate: () => true });
  answered();
  await read;
  assert.equal(client.getQueryData(queryKey), "active");
  stop();
  client.clear();
});

test("a patch leaves a query that waits to be read again waiting", () => {
  const client = new QueryClient();
  const queryKey = ["overview"];
  client.setQueryData(queryKey, "building");
  client.invalidateQueries({ queryKey });
  patchLive(client, queryKey, () => client.setQueryData(queryKey, "active"));
  assert.equal(client.getQueryData(queryKey), "active");
  assert.equal(client.getQueryState(queryKey)?.isInvalidated, true);
  client.clear();
});

test("after a gap, a first load is read again once it answered, whatever else hangs", async () => {
  const client = new QueryClient();
  const states = ["building", "active"];
  const answers: (() => void)[] = [];
  const queryKey = ["overview"];
  const stop = new QueryObserver(client, {
    queryKey,
    queryFn: () => {
      const answer = states.shift();
      return new Promise((done) => answers.push(() => done(answer)));
    },
  }).subscribe(() => {});
  void client.prefetchQuery({
    queryKey: ["hidden"],
    queryFn: () => new Promise(() => {}),
  });
  const read = readAfterGap(client, () => true);
  answers[0]?.();
  await read;
  await setImmediate();
  answers[1]?.();
  await setImmediate();
  assert.equal(client.getQueryData(queryKey), "active");
  stop();
  client.clear();
});

test("after a gap, a first load that fails isn't read again", async () => {
  const client = new QueryClient();
  let reads = 0;
  let refuse = () => {};
  const stop = new QueryObserver(client, {
    queryKey: ["reveal"],
    retry: false,
    queryFn: () => {
      reads++;
      return new Promise((_, fail) => {
        refuse = () => fail(new Error("cancelled"));
      });
    },
  }).subscribe(() => {});
  const read = readAfterGap(client, () => true);
  refuse();
  await read;
  await setImmediate();
  assert.equal(reads, 1);
  stop();
  client.clear();
});

test("a call during a run that fails gets its run, the last failure is thrown", async () => {
  const state = { running: false, again: false };
  const ends: (() => void)[] = [];
  const run = () => new Promise<void>((_, fail) => ends.push(fail));
  const first = oneAtATime(state, run);
  await oneAtATime(state, run);
  await oneAtATime(state, run);
  ends[0]?.();
  await setImmediate();
  assert.equal(ends.length, 2);
  ends[1]?.();
  await assert.rejects(first);
  assert.deepEqual(state, { running: false, again: false });
});
