// The map of an environment's services: which column each is in, and that
// lines neither cross needlessly nor run behind a name. Run by
// `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import { layoutServices, type MapService } from "./mapLayout.ts";

const service = (name: string): MapService => ({
  name: name.replace(/[*!]/, ""),
  front: name.endsWith("*"),
  data: name.endsWith("!"),
});
const map = (services: string, links: string) =>
  layoutServices(
    services.split(" ").map(service),
    links
      .split(" ")
      .filter(Boolean)
      .map((l) => {
        const [from, to = ""] = l.split(">");
        return { from, to };
      }),
  );
const columns = (m: ReturnType<typeof map>) =>
  Object.fromEntries([...m.places].map(([n, p]) => [n, p.column]));

test("visitors' services come first, databases last, workers beside what they call", () => {
  const m = map(
    "web* api worker db! cache!",
    "web>api web>cache api>db worker>db",
  );
  assert.deepEqual(columns(m), { web: 0, api: 1, worker: 1, db: 2, cache: 2 });
});

test("a public service another one calls sits after it", () => {
  assert.deepEqual(columns(map("web* api* db!", "web>api api>db")), {
    web: 0,
    api: 1,
    db: 2,
  });
});

test("services that point at each other still get a place each", () => {
  const m = map("a b c", "a>b b>c c>a");
  assert.equal(new Set([...m.places.values()].map((p) => p.column)).size, 3);
  assert.equal(m.lines.length, 3);
});

test("two services that use each other have a line each, a row apart", () => {
  const m = map("a b c", "a>b b>c a>c c>a");
  assert.deepEqual(m.lines.map((l) => l.link).sort(), [
    "a b",
    "a c",
    "b c",
    "c a",
  ]);
  const [one, other] = m.lines
    .filter((l) => l.points.length === 3)
    .map((l) => l.points[1]?.row ?? 0);
  assert.ok(Math.abs((one ?? 0) - (other ?? 0)) > 0.999);
});

test("a service nothing links keeps a row of its own", () => {
  const m = map("web* db! cron", "web>db");
  const [web, cron] = [m.places.get("web"), m.places.get("cron")];
  assert.ok(web && cron && web.column === cron.column);
  assert.ok(Math.abs(web.row - cron.row) >= 1);
});

test("in a big environment, names and passing lines keep a row apart", () => {
  const m = map(
    "storefront* admin* partner* catalog orders payments search mailer images scheduler catalog-db! orders-db! cache! queue! files!",
    "storefront>catalog storefront>orders storefront>search storefront>cache admin>catalog admin>orders partner>orders catalog>catalog-db catalog>files search>catalog-db orders>payments orders>orders-db orders>queue payments>orders-db mailer>queue images>queue images>files scheduler>orders-db",
  );
  const points = [
    ...m.places.values(),
    ...m.lines.flatMap((l) => l.points.slice(1, -1)),
  ];
  for (const [i, a] of points.entries())
    for (const b of points.slice(i + 1))
      assert.ok(
        a.column !== b.column || Math.abs(a.row - b.row) > 0.999,
        `${JSON.stringify(a)} and ${JSON.stringify(b)} overlap`,
      );
  let crossings = 0;
  const steps = m.lines.flatMap((l) =>
    l.points.slice(1).map((p, i) => [l.points[i] ?? p, p] as const),
  );
  for (const [a, b] of steps)
    for (const [c, d] of steps)
      if (a.column === c.column && a.row < c.row && b.row > d.row) crossings++;
  assert.ok(crossings <= 2, `${crossings} crossings`);
});
