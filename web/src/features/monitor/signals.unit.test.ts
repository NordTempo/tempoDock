// The numbers behind Monitor's charts, and which release gets the blame.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { OutgoingPoint } from "../../data/outgoing.ts";
import type { Release, TrafficPoint } from "../../data/types.ts";
import { rangeOf } from "./range.ts";
import {
  aroundRelease,
  failingSince,
  outgoingSeries,
  perMinute,
  quantile,
  releaseAt,
  type Span,
  served,
  slices,
  timed,
  trafficSeries,
} from "./signals.ts";

const minute = 60_000;
const now = Date.parse("2026-12-01T23:00:00Z");
const ago = (minutes: number) => now - minutes * minute;

const point = (t: number, requests: number, failed = 0) =>
  ({
    time: new Date(t).toISOString(),
    requests,
    status_4xx: 0,
    status_5xx: failed,
    bytes: 0,
    avg_duration_ms: 10,
  }) as TrafficPoint;

/** A point every 10 minutes for 3 hours, `failed(minutes ago)` of 100 failing. */
const traffic = (failed: (ago: number) => number) =>
  Array.from({ length: 18 }, (_, i) => (18 - i) * 10).map((m) =>
    point(ago(m), 100, failed(m)),
  );

const release = (number: number, minutesAgo: number, status = "superseded") =>
  ({
    number,
    status,
    finished_at: new Date(ago(minutesAgo)).toISOString(),
  }) as Release;

const releases = [
  release(6, 30, "active"),
  release(5, 70),
  release(4, 80, "failed"),
  release(3, 500),
];

test("served adds up only what falls in the stretch", () => {
  const s = served(
    timed([
      { ...point(ago(3), 10, 1), latency: [1, 9] },
      { ...point(ago(2), 5), latency: [5, 0] },
      point(ago(1), 7),
    ]),
    [ago(3), ago(1)],
  );
  assert.deepEqual(
    [s.requests, s.server, s.ms, s.latency],
    [15, 1, 150, [6, 9]],
  );
});

test("a release's own hour counts for neither side, its minutes do", () => {
  const live = ago(40);
  const hourly = [180, 120, 60].map((m) => point(ago(m), 6000));
  const minutes = Array.from({ length: 180 }, (_, i) => 180 - i).map((m) =>
    point(ago(m), 100, m <= 40 ? 10 : 0),
  );
  const rate = ({ requests, minutes }: { requests: number; minutes: number }) =>
    requests / minutes;

  const fine = trafficSeries(hourly, minutes, ago(180), now);
  assert.equal(rate(fine.over([live, now])), 100);
  assert.equal(fine.over([live, now]).server, 400);
  assert.equal(fine.over([ago(180), live]).server, 0);

  const coarse = trafficSeries(hourly, minutes, now, now);
  assert.deepEqual(
    [ago(180), ago(90)].map((from) => rate(coarse.over([from, now]))),
    [100, 100],
  );
  assert.equal(coarse.over([ago(180), ago(90)]).requests, 6000);
  assert.equal(rate(coarse.over([ago(50), ago(20)])), 100, "within one hour");
});

test("where the minutes start, the hour with the same start doesn't count", () => {
  const start = ago(60);
  const { over } = trafficSeries(
    [point(start, 60)],
    [point(start, 7)],
    start,
    now,
  );
  assert.equal(over([start, now]).requests, 7);
});

/** One request the first of these minutes ago, two the second, and so on. */
const at = (minutes: number[]) => minutes.map((m, i) => point(ago(m), i + 1));

const shapes: { shape: string; points: TrafficPoint[]; end?: number }[] = [
  { shape: "no points", points: [] },
  { shape: "gaps", points: at([175, 174, 90, 3, 1]) },
  { shape: "out of order", points: at([2, 170, 9, 40, 3]) },
  { shape: "a minute twice", points: at([8, 5, 5, 5, 2]) },
  {
    shape: "the hour the clocks go back",
    points: [
      "02:40:00+02:00",
      "02:50:00+02:00",
      "02:00:00+01:00",
      "02:40:00+01:00",
    ].map((time, i) => ({ ...point(0, i + 1), time: `2026-10-25T${time}` })),
    end: Date.parse("2026-10-25T02:00:00Z"),
  },
];

for (const { shape, points, end = now } of shapes)
  test(`every slice counts its own points: ${shape}`, () => {
    const parts = slices([end - 180 * minute, end], 2 * minute);
    const { over } = trafficSeries([], points, 0, end);
    const own = ([from, to]: Span) =>
      points
        .filter((p) => Date.parse(p.time) >= from && Date.parse(p.time) < to)
        .reduce((n, p) => n + p.requests, 0);
    const counted = parts.map((s) => over(s).requests);
    assert.deepEqual(counted, parts.map(own));
    assert.equal(
      counted.reduce((a, b) => a + b, 0),
      points.reduce((n, p) => n + p.requests, 0),
    );
  });

test("a series reads each point's time once, however many slices it has", (t) => {
  const day = Array.from({ length: 1440 }, (_, i) => point(ago(1440 - i), 1));
  const calls = day.map(
    ({ time }) => ({ time, requests: 1, refused: 0 }) as OutgoingPoint,
  );
  const parts = slices([ago(1440), now], 10 * minute);
  const parse = t.mock.method(Date, "parse");
  parts.map(trafficSeries([], day, 0, now).over);
  assert.equal(parse.mock.callCount(), day.length);
  parts.map(outgoingSeries(calls, minute, now));
  assert.equal(parse.mock.callCount(), 2 * day.length);
});

test("the range reaches back to a stretch picked days ago", () => {
  const at = (minutes: number) =>
    rangeOf({ range: "3h", from: ago(minutes), to: ago(minutes - 5) }, now);
  assert.equal(at(180), "3h");
  assert.equal(at(200), "24h");
  assert.equal(at(2 * 24 * 60), "7d");
  assert.equal(at(90 * 24 * 60), "30d");
});

test("quantile agrees with the server's (internal/core/traffic.go)", () => {
  const bounds = [5, 10, 25, 50, 100, 250, 500, 1000, 2500];
  const latency = [0, 0, 0, 2, 2, 0, 0, 0, 0, 0];
  assert.equal(quantile(latency, bounds, 0.5), 50);
  assert.equal(quantile(latency, bounds, 0.95), 95);
  assert.equal(quantile([0, 0, 0, 0, 0, 0, 0, 0, 0, 2], bounds, 1), 5000);
  assert.equal(quantile([], bounds, 0.95), undefined);
});

test("slices cover the stretch, the last one short", () => {
  assert.deepEqual(slices([0, 25], 10), [
    [0, 10],
    [10, 20],
    [20, 25],
  ]);
});

test("a stretch reads the output of the release live at its end", () => {
  assert.equal(releaseAt(releases, [ago(90), ago(60)])?.number, 5);
  assert.equal(releaseAt(releases, [ago(90), ago(75)])?.number, 3);
  assert.equal(releaseAt(releases, [ago(900), ago(800)]), undefined);
});

test("the first release that fails is named, not the one after it", () => {
  const found = failingSince(
    traffic((m) => (m <= 70 ? 6 : 0)),
    releases,
    now,
  );
  assert.equal(found?.release.number, 5);
  assert.equal(found?.before.release.number, 3);
  assert.equal(found?.share, 6);
  assert.equal(found?.before.share, 0);
});

test("no release is blamed without reason", () => {
  const since = (failed: (ago: number) => number) =>
    failingSince(traffic(failed), releases, now);
  assert.equal(
    since(() => 0),
    undefined,
    "nothing fails",
  );
  assert.equal(
    since(() => 6),
    undefined,
    "it failed before too",
  );
  assert.equal(
    since((m) => (m > 60 && m <= 70 ? 50 : 0)),
    undefined,
    "it stopped",
  );
  assert.equal(
    failingSince(
      traffic(() => 0).concat(point(ago(1), 3, 3)),
      [release(7, 2, "active"), ...releases],
      now,
    ),
    undefined,
    "too few requests since",
  );
});

test("outgoing requests a minute count only whole points and the time so far", () => {
  const over = outgoingSeries(
    [
      [15, 100, 0],
      [10, 50, 25],
      [5, 30, 0],
      [0, 8, 1],
    ].map(
      ([m = 0, requests = 0, refused = 0]) =>
        ({
          time: new Date(ago(m)).toISOString(),
          requests,
          refused,
          failed: 0,
          latency: [requests, 0],
        }) as OutgoingPoint,
    ),
    5 * minute,
    now + 2 * minute,
  );
  assert.deepEqual(over([ago(12), ago(3)]), {
    requests: 50,
    refused: 25,
    latency: [50, 0],
    minutes: 5,
  });
  assert.equal(perMinute(over([ago(5), now + 2 * minute])), 38 / 7);
  assert.equal(perMinute(over([now, now + minute])), 4);
  assert.equal(perMinute({ requests: 9, minutes: 1 }), undefined);
});

test("rates around a release leave out time Dock wasn't counting", () => {
  const steady = Array.from(
    { length: 48 },
    (_, i) =>
      ({
        time: new Date(ago((i + 1) * 60)).toISOString(),
        requests: 600,
        refused: 0,
        failed: 0,
        latency: [600],
      }) as OutgoingPoint,
  );
  const around = (from: number, to: number, live: number, counted: number) =>
    aroundRelease(
      steady,
      60 * minute,
      [ago(from), ago(to)],
      ago(live),
      ago(counted),
      now,
    );
  const day = 24 * 60;
  assert.deepEqual(around(30 * day, 0, day, 2 * day), {
    before: 10,
    since: 10,
  });
  assert.equal(around(30 * day, 0, day, day), undefined, "counted since then");
  assert.equal(around(605, 595, 600, 2 * day), undefined, "within one hour");
  assert.deepEqual(around(1000, 500, 750, 2 * day), { before: 10, since: 10 });
});
