// What a log view asks the server for.
import assert from "node:assert/strict";
import { test } from "node:test";
import { LOG_CAP, logsPath } from "./logsPath.ts";

const ref = { project: "shop", environment: "production", service: "web" };
const asked = (...backlog: Parameters<typeof logsPath>) =>
  new URL(logsPath(...backlog), "http://dock").searchParams;

test("a view asks for no more lines than it keeps", () => {
  for (const [tail, lines] of [
    [0, LOG_CAP],
    [100, 100],
    [LOG_CAP, LOG_CAP],
    [250_000, LOG_CAP],
  ] as const) {
    assert.equal(asked(ref, 7, { tail }).get("tail"), String(lines));
  }
});

test("a stretch of time asks for all of it: the server cuts at until after tail", () => {
  const until = "2026-12-01T12:10:00.000Z";
  const query = asked(ref, 7, {
    tail: 0,
    since: "2026-12-01T12:00:00.000Z",
    until,
    follow: false,
  });
  assert.equal(query.get("tail"), "0");
  assert.equal(query.get("until"), until);
  assert.equal(query.get("follow"), "false");
});
