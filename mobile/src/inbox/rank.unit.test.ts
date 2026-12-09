import assert from "node:assert/strict";
import { test } from "node:test";
import { bucket, sections } from "./rank.ts";

test("a failed deploy with the old release serving affects nobody", () => {
  assert.equal(
    bucket({ kind: "deploy_failed", severity: "critical" }),
    "unaffected",
  );
});

test("an unknown critical kind is shown as affecting users", () => {
  assert.equal(bucket({ kind: "brand_new", severity: "critical" }), "affected");
  assert.equal(
    bucket({ kind: "brand_new", severity: "warning" }),
    "unaffected",
  );
});

test("sections put agents first and sort critical, then newest", () => {
  const at = (h: number) => new Date(Date.UTC(2026, 11, 9, h)).toISOString();
  const got = sections([
    { kind: "disk", severity: "warning", updated_at: at(9) },
    { kind: "uptime_down", severity: "warning", updated_at: at(10) },
    { kind: "access_request", severity: "warning", updated_at: at(8) },
    { kind: "error_spike", severity: "critical", updated_at: at(7) },
    { kind: "unhealthy", severity: "warning", updated_at: at(11) },
  ]);
  assert.deepEqual(
    got.waiting.map((a) => a.kind),
    ["access_request"],
  );
  assert.deepEqual(
    got.affected.map((a) => a.kind),
    ["error_spike", "unhealthy", "uptime_down"],
  );
  assert.deepEqual(
    got.unaffected.map((a) => a.kind),
    ["disk"],
  );
});
