// Which level each line gets when a stack trace follows an error.
// Run by `pnpm check:unit` (node --test): pure functions, no browser.
import assert from "node:assert/strict";
import { test } from "node:test";
import { carryLevels, logLevel } from "./logLevel.ts";

const levels = (...lines: [stream: string, text: string][]) =>
  carryLevels(
    lines.map(([stream, text]) => ({ stream, text, level: logLevel(text) })),
  );

test("a stack trace keeps its error's level, the next line doesn't", () => {
  assert.deepEqual(
    levels(
      ["stderr", "Error: connect ECONNREFUSED 10.0.0.4:5432"],
      ["stderr", "    at TCPConnectWrap.afterConnect (node:net:1595:16)"],
      ["stderr", "    at Object.query (/app/db.js:12:9)"],
      ["stderr", "listening on :3000"],
      ["stderr", "    indented, but under a plain line"],
    ),
    ["error", "error", "error", null, null],
  );
});

test("a line of the other stream in between doesn't end the trace", () => {
  assert.deepEqual(
    levels(
      ["stderr", "panic: nil map"],
      ["stdout", "GET /health 200"],
      ["stderr", "\t/app/main.go:42 +0x1d"],
    ),
    ["error", null, "error"],
  );
});
