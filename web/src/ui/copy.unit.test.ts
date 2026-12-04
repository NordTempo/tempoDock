import assert from "node:assert/strict";
import { globSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

// The web directory, whichever directory the tests run from.
const web = join(dirname(fileURLToPath(import.meta.url)), "../..");

const sources = () =>
  globSync(["src/**/*.ts", "src/**/*.tsx"], { cwd: web }).filter(
    (f) => !f.endsWith(".gen.ts") && !f.endsWith("schema.d.ts"),
  );

// A count's ending comes from plural (format.ts), which says "1 day" and
// "2 days" and takes an irregular word's plural. `n === 1 ? "s" : ""`
// after a count is a verb ("keeps"), which plural doesn't make.
test("counts use plural, not a hand-rolled ending", () => {
  const found: string[] = [];
  for (const file of sources()) {
    readFileSync(join(web, file), "utf8")
      .split("\n")
      .forEach((line, i) => {
        if (/=== 1 \? "" : "s"|!== 1 \? "s" : ""/.test(line)) {
          found.push(`${file}:${i + 1}`);
        }
      });
  }
  assert.deepEqual(found, [], 'write plural(n, "day") instead');
});

// Comment lines wider than 100 columns left in the UI (2026-12-04: lines
// extended in place). The test fails above it, and below it so that a
// rewrapped line lowers it and no new one slips into the gap.
const longCommentBudget = 14;

test("comments fit the line", () => {
  const found: string[] = [];
  for (const file of sources()) {
    readFileSync(join(web, file), "utf8")
      .split("\n")
      .forEach((line, i) => {
        if (/^\s*(\/\/|\/\*\*|\* |\*$)/.test(line) && line.length > 100) {
          found.push(`${file}:${i + 1}`);
        }
      });
  }
  assert.equal(
    found.length,
    longCommentBudget,
    `${found.length} comment lines are over 100 columns, budget ${longCommentBudget}: rewrap the paragraph you edited; once under it, lower the budget\n${found.join("\n")}`,
  );
});
