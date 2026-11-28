// Which step a failed release is shown failing on.
import assert from "node:assert/strict";
import { test } from "node:test";
import { endedStep } from "./failedStep.ts";

const none = { built: false, started: false, healthy: false };

test("a container that won't start fails Start, not Build", () => {
  const error =
    "start container: start container dock_p12_e31_s34_r33: failed to bind host port 127.0.0.1:20012/tcp: address already in use";
  // Built from source, and an image pulled without a Built event.
  assert.equal(
    endedStep({ ...none, built: true, error, error_code: "deploy_failed" }),
    1,
  );
  assert.equal(endedStep({ ...none, error, error_code: "deploy_failed" }), 1);
  assert.equal(
    endedStep({
      ...none,
      error: "pre-deploy command exited with code 1 after 2s",
    }),
    1,
  );
});

test("build, health check and cutover failures stay on their steps", () => {
  assert.equal(
    endedStep({ ...none, error: "build: exit 1", error_code: "build_failed" }),
    0,
  );
  assert.equal(endedStep({ ...none, error: "canceled by ada" }), 0);
  assert.equal(
    endedStep({ ...none, built: true, error: "canceled by ada" }),
    1,
  );
  assert.equal(
    endedStep({
      built: true,
      started: true,
      healthy: false,
      error_code: "health_check_failed",
    }),
    2,
  );
  assert.equal(
    endedStep({ built: true, started: true, healthy: true, error: "route: x" }),
    3,
  );
});
