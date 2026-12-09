import assert from "node:assert/strict";
import { test } from "node:test";
import { ago } from "./format.ts";

test("ago steps from minutes to hours to days", () => {
  const now = Date.parse("2026-12-09T12:00:00Z");
  assert.equal(ago("2026-12-09T11:59:40Z", now), "now");
  assert.equal(ago("2026-12-09T11:55:00Z", now), "5m");
  assert.equal(ago("2026-12-09T09:00:00Z", now), "3h");
  assert.equal(ago("2026-12-07T12:00:00Z", now), "2d");
});
