// Which projects fold into Quiet lines on the Projects page. Run by
// `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { BoardProject } from "./boardData";
import { splitQuiet } from "./quiet.ts";

const now = Date.parse("2026-12-13T10:00:00Z");
const day = 86_400_000;
const project = (name: string, daysAgo: number, rank = 0) =>
  ({
    overview: { project: { name } },
    rank,
    last: now - daysAgo * day,
  }) as BoardProject;
const names = (ps: BoardProject[]) => ps.map((p) => p.overview.project.name);

test("under 10 projects every one is a cell", () => {
  const ps = Array.from({ length: 9 }, (_, i) => project(`p${i}`, 30 + i));
  assert.deepEqual(splitQuiet(ps, 3, now).quiet, []);
});

test("a calm week tops the one busy project up to a full row", () => {
  const ps = [
    project("busy", 1),
    ...Array.from({ length: 9 }, (_, i) => project(`q${i}`, 10 + i)),
  ];
  const { cells, quiet } = splitQuiet(ps, 3, now);
  assert.deepEqual(names(cells), ["busy", "q0", "q1"]);
  assert.equal(quiet.length, 7);
});

test("fewer than 4 quiet projects stay cells", () => {
  const ps = [
    ...Array.from({ length: 7 }, (_, i) => project(`b${i}`, 1, i % 2)),
    ...Array.from({ length: 3 }, (_, i) => project(`q${i}`, 20)),
  ];
  assert.deepEqual(splitQuiet(ps, 3, now).quiet, []);
});

test("a problem keeps an old project in a cell", () => {
  const ps = [
    project("broken", 40, 4),
    ...Array.from({ length: 11 }, (_, i) => project(`q${i}`, 10 + i)),
  ];
  const { cells } = splitQuiet(ps, 2, now);
  assert.deepEqual(names(cells), ["broken", "q0"]);
});
