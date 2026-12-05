// Quoting values for the CLI hints' shell commands.
// Run by `pnpm check:unit` (node --test): pure functions, no browser.
import assert from "node:assert/strict";
import { test } from "node:test";
import { shellQuote } from "./shellQuote.ts";

test("plain words stay bare", () => {
  for (const v of ["shop.example.com", "/pricing", "page:/a/b", "v1.2-rc"]) {
    assert.equal(shellQuote(v), v);
  }
});

test("everything else is single-quoted", () => {
  assert.equal(shellQuote(""), "''");
  assert.equal(shellQuote("/ > /pricing"), "'/ > /pricing'");
  assert.equal(shellQuote("$(rm -rf ~)`x`"), "'$(rm -rf ~)`x`'");
  assert.equal(shellQuote("it's"), "'it'\\''s'");
});
