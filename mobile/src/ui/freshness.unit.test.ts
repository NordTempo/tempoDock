import assert from "node:assert/strict";
import { test } from "node:test";
import { freshness } from "./freshness.ts";

const now = Date.parse("2026-12-09T12:00:00Z");
const minutesAgo = (m: number) => now - m * 60_000;

test("offline says how old the data is where age matters", () => {
  const of = { offline: true, fetching: false, updatedAt: minutesAgo(12) };
  assert.equal(freshness(of, true, now), "Offline · updated 12m ago");
  assert.equal(freshness(of, false, now), "Offline");
});

test("old data says its age only while it refreshes", () => {
  const of = { offline: false, fetching: true, updatedAt: minutesAgo(120) };
  assert.equal(freshness(of, true, now), "Updated 2h ago");
  assert.equal(freshness({ ...of, fetching: false }, true, now), undefined);
  assert.equal(
    freshness({ ...of, updatedAt: minutesAgo(0.5) }, true, now),
    undefined,
  );
});
