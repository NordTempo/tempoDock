import assert from "node:assert/strict";
import { test } from "node:test";
import { FLUSH_EVERY, lineBuffer } from "./lineBuffer.ts";
import { LOG_CAP } from "./logsPath.ts";

/** Writes a line every `gap` ms for `ms`; returns each render's time and lines. */
function follow(gap: number, ms: number) {
  const buffer = lineBuffer<number>();
  const renders: { at: number; lines: number[] }[] = [];
  let due: number | null = null;
  for (let now = 0; now < ms; now++) {
    if (now % gap === 0) {
      const wait = buffer.push(now / gap, now);
      if (wait !== null) due = now + wait;
    }
    if (due !== null && now >= due) {
      due = null;
      renders.push({ at: now, lines: buffer.take(now) });
    }
  }
  return renders;
}

test("a busy log renders four times a second and loses no line", () => {
  const renders = follow(1, 10_000);
  assert.equal(renders[0]?.at, 0);
  const settled = renders.filter((r) => r.at >= 2 * FLUSH_EVERY);
  assert.ok(settled.length <= 9500 / FLUSH_EVERY, `${settled.length} renders`);
  const lines = renders.flatMap((r) => r.lines);
  assert.deepEqual(lines, [...lines.keys()]);
});

test("a quiet log's lines each render at once", () => {
  assert.deepEqual(
    follow(FLUSH_EVERY, 2000).map((r) => r.at),
    [0, 250, 500, 750, 1000, 1250, 1500, 1750],
  );
});

test("a short backlog is all there within twice the time it took", () => {
  const buffer = lineBuffer<number>();
  assert.equal(buffer.push(0, 1000), 0);
  buffer.take(1000);
  assert.equal(buffer.push(1, 1040), 0);
  buffer.take(1040);
  assert.equal(buffer.push(2, 1050), 40);
});

test("lines nobody renders stop at the cap, the newest kept", () => {
  const buffer = lineBuffer<number>();
  const last = 10 * LOG_CAP + 7;
  for (let n = 0; n <= last; n++) buffer.push(n, n);
  const kept = buffer.take(last);
  assert.ok(kept.length >= LOG_CAP && kept.length < 2 * LOG_CAP);
  assert.equal(kept.at(-1), last);
  assert.equal(kept[0], last - kept.length + 1);
});
