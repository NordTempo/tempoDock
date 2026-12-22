import assert from "node:assert/strict";
import { test } from "node:test";
import { releaseState, serviceState } from "./describe.ts";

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

test("a live release without a container is a failure", () => {
  const none = { status: { state: "none" as const } };
  assert.deepEqual(
    serviceState({ service: none, active_release: { number: 3 } }),
    { tone: "fail", line: "no container" },
  );
  assert.deepEqual(serviceState({ service: none }), {
    tone: "off",
    line: "not deployed",
  });
});

test("a release status this app doesn't know yet still has a dot and a word", () => {
  assert.deepEqual(releaseState("superseded"), {
    tone: "off",
    word: "replaced",
  });
  assert.deepEqual(releaseState("rolling_out"), {
    tone: "warn",
    word: "rolling out",
  });
});
