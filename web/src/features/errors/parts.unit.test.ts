// How an error reads on the Errors page and its own page.
// Run by `pnpm check:unit` (node --test): pure functions, no browser.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { ErrorIssue } from "./data.ts";
import { reason, says, spikeText, titleOf } from "./parts.ts";

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();

const issue = (over: Partial<ErrorIssue>): ErrorIssue => ({
  id: 1,
  fingerprint: "0011223344556677",
  source: "logs",
  state: "ongoing",
  title: "Error: boom",
  project: "shop",
  environment: "production",
  service: "web",
  count: 38,
  trend: Array.from({ length: 24 }, () => 0).fill(3, 20),
  first_seen: ago(5000),
  last_seen: ago(5),
  ...over,
});

test("a title leaves out what isn't the error", () => {
  for (const [logged, read] of [
    [
      'UTC [999] ERROR:  column "createdAt" does not exist at character 21',
      'column "createdAt" does not exist at character 21',
    ],
    [
      'CET [31] app@shop FATAL:  role "app" does not exist',
      'role "app" does not exist',
    ],
    [
      "\u001b[31m[auth][error]\u001b[0m CallbackError",
      "[auth][error] CallbackError",
    ],
    ["⨯ Error: The stream closed early.", "Error: The stream closed early."],
    ["[worker] job 991 failed", "[worker] job 991 failed"],
    ["GET /healthz ERROR: timeout", "GET /healthz ERROR: timeout"],
  ] as const)
    assert.equal(titleOf(issue({ title: logged })), read);
  assert.equal(
    titleOf(issue({ source: "traffic", title: "5xx answers" })),
    "Requests failing with 5xx",
  );
});

const text = (over: Partial<ErrorIssue>) => {
  const { lead, rest } = says(issue(over));
  return lead + rest;
};

test("an open error says whether it happens, how often and who notices", () => {
  assert.equal(
    text({}),
    "Happening as usual, 12 times in 24 hours. Seen in the logs only.",
  );
  assert.match(
    text({ state: "new", source: "frontend" }),
    /^Happening now, 38 times since \w+ \d+ \d\d:\d\d\. Visitors hit it in their browser\.$/,
  );
  assert.equal(
    text({ state: "regressed", source: "traffic", regressed_at: ago(125) }),
    "Came back 2h ago, 12 times in 24 hours. Requests to it failed.",
  );
  assert.equal(
    text({ last_seen: ago(120) }),
    "Stopped, last seen 2h ago. Happened 12 times in 24 hours.",
  );
  assert.equal(
    text({ state: "regressed", regressed_at: ago(3 * 24 * 60) }),
    text({}),
  );
});

test("a fixed or hidden error says why it is gone", () => {
  assert.equal(
    text({
      state: "ignored",
      ignored_until_spike: true,
      ignored_by: "Dock",
      ignored_at: ago(120),
    }),
    "Hidden until it spikes, by Dock 2h ago.",
  );
  assert.equal(
    text({ state: "resolved", resolved_by: "ada", resolved_at: ago(120) }),
    "Fixed, marked by ada 2h ago.",
  );
  assert.equal(
    text({ state: "resolved", resolved_at: ago(120) }),
    "Closed by itself 2h ago, after a week without it.",
  );
  assert.equal(
    text({
      state: "resolved",
      resolved_by: "ada",
      ignored_at: ago(3000),
      last_seen: ago(3060),
    }),
    "No longer hidden, last seen 2d ago. It comes back if it happens again.",
  );
});

test("a spike says its rate, and back lasts a day", () => {
  const spike = { since: ago(60), usual: 3 };
  assert.equal(
    spikeText(issue({ spike, trend: [0, 412, 2] })),
    "412 in an hour, usually 3",
  );
  assert.equal(reason(issue({ spike })), "spiking");
  const back = (min: number) =>
    reason(issue({ state: "regressed", regressed_at: ago(min) }));
  assert.equal(back(60), "back");
  assert.equal(back(25 * 60), "");
});
