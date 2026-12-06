// Quoting values for the CLI hints' shell commands.
// Run by `pnpm check:unit` (node --test): pure functions, no browser.
import assert from "node:assert/strict";
import { globSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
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

// A CLI hint is pasted into a shell, where `$` and backticks inside double
// quotes still expand: a `dock` command in the UI quotes its values with
// shellQuote, never JSON.stringify.
test("CLI hints quote for the shell", () => {
  const web = join(dirname(fileURLToPath(import.meta.url)), "../..");
  const hint = "`dock ";
  const json = "JSON.stringify(";
  const found: string[] = [];
  for (const file of globSync(["src/**/*.ts", "src/**/*.tsx"], { cwd: web })) {
    readFileSync(join(web, file), "utf8")
      .split("\n")
      .forEach((line, i) => {
        if (line.includes(hint) && line.includes(json)) {
          found.push(`${file}:${i + 1}`);
        }
      });
  }
  assert.deepEqual(
    found,
    [],
    "quote a CLI hint's values with shellQuote (src/ui/shellQuote.ts)",
  );
});
