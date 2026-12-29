// .env text pasted or read from a file.
// Run by `pnpm check:unit` (node --test): pure functions, no browser.
import assert from "node:assert/strict";
import { test } from "node:test";
import { parseDotenv } from "./dotenv.ts";

test("a quoted value keeps its lines and drops the comment after it", () => {
  const { vars, unread } = parseDotenv(
    [
      "# comment",
      "export A = two words # note",
      'B="a #b" # it\'s a "note"',
      "C='abc'\t# note",
      'D="say \\"hi\\" for \\$5 in C:\\\\new"',
      'KEY="-----BEGIN KEY-----',
      "abcd==",
      '-----END KEY-----"',
      'E=""',
      "F=it's",
      "G=\u00a0'x' ",
    ].join("\r\n"),
  );
  assert.deepEqual(unread, []);
  assert.deepEqual(Object.fromEntries(vars.map((v) => [v.name, v.value])), {
    A: "two words",
    B: "a #b",
    C: "abc",
    D: 'say "hi" for $5 in C:\\new',
    KEY: "-----BEGIN KEY-----\nabcd==\n-----END KEY-----",
    E: "",
    F: "it's",
    G: "x",
  });
});

test("lines that aren't variables are named", () => {
  const { vars, unread } = parseDotenv(
    "A='x\ny'\nNOEQUALS\nB=\"a\"b\nC=3\nD='open\nE=5",
  );
  assert.deepEqual(unread, [3, 4, 6]);
  assert.deepEqual(
    vars.map((v) => v.name),
    ["A", "C", "E"],
  );
});
