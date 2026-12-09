import assert from "node:assert/strict";
import { test } from "node:test";
import { serviceState } from "./describe.ts";

const running = { status: { state: "running" as const } };

test("a failed deploy newer than the live release says both", () => {
  assert.deepEqual(
    serviceState({
      service: running,
      active_release: { number: 47 },
      last_failed_deploy: { number: 48 },
    }),
    { tone: "warn", line: "release 48 failed, 47 serving" },
  );
});

test("a failure older than the live release is forgotten", () => {
  assert.deepEqual(
    serviceState({
      service: running,
      active_release: { number: 49 },
      last_failed_deploy: { number: 48 },
    }),
    { tone: "ok", line: "release 49" },
  );
});
