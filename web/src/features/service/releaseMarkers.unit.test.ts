// Which releases a chart marks, and when.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { Release } from "../../data/types.ts";
import { releaseMarkers } from "./releaseMarkers.ts";

const release = (number: number, status: Release["status"], at: string) =>
  ({
    number,
    status,
    created_at: "2026-12-01T10:00:00Z",
    finished_at: at,
  }) as Release;

test("a chart marks what went live in its range, not what failed", () => {
  const from = Date.parse("2026-12-01T11:00:00Z");
  const marks = releaseMarkers(
    [
      release(4, "active", "2026-12-01T12:30:00Z"),
      release(3, "failed", "2026-12-01T12:00:00Z"),
      release(2, "superseded", "2026-12-01T11:30:00Z"),
      release(1, "superseded", "2026-12-01T10:30:00Z"),
    ],
    from,
  );
  assert.deepEqual(
    marks.map((m) => m.short),
    ["r4", "r2"],
  );
  assert.equal(marks[0]?.t, Date.parse("2026-12-01T12:30:00Z"));
});
