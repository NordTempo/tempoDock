import assert from "node:assert/strict";
import { test } from "node:test";
import { sseParser } from "./sse.ts";

test("events split across chunks come out whole", () => {
  const parse = sseParser();
  assert.deepEqual(parse(': hi\nevent: release\ndata: {"a"'), []);
  assert.deepEqual(parse(":1}\n\nevent: audit\r\ndata: x\r\ndata: y\r\n\r\n"), [
    { event: "release", data: '{"a":1}' },
    { event: "audit", data: "x\ny" },
  ]);
});
