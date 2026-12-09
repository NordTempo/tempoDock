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

test("a CRLF split across chunks ends one line", () => {
  const parse = sseParser();
  assert.deepEqual(parse("data: x\r"), []);
  assert.deepEqual(parse(""), []);
  assert.deepEqual(parse("\ndata: y\r\n\r\n"), [
    { event: "message", data: "x\ny" },
  ]);
});

test("an event past the limit throws", () => {
  const parse = sseParser(8);
  assert.throws(() => parse("data: 0123456789"));
  assert.throws(() => sseParser(7)("data: 0123\ndata: 4567\n"));
  assert.throws(() => sseParser(8)("data: 0123456789\n\n"));
  assert.throws(() => sseParser(8)("data:\n".repeat(9)));
});

test("a stream fed one character at a time parses the same", () => {
  const text = "event: a\r\ndata: x\r\n\r\n: hi\ndata: y\rdata: z\n\n";
  const parse = sseParser();
  const events = [...text].flatMap((c) => parse(c));
  assert.deepEqual(events, sseParser()(text));
  assert.equal(events.length, 2);
});
