// What the move dialog works out. Run by `pnpm check:unit`.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { EnvironmentView } from "../../data/types.ts";
import { moveCli, moveLabel, newNames, placesFor, takenIn } from "./form.ts";

const env = (name: string, kind: string, more = {}) =>
  ({
    environment: { name, kind },
    services: [],
    archived: [],
    databases: [],
    ...more,
  }) as unknown as EnvironmentView;

test("a taken name gets the project in front, a typed one wins", () => {
  assert.deepEqual(
    newNames(["web", "db", "mailer"], ["web", "db"], "tickets", { db: "" }),
    { web: "tickets-web", db: "", mailer: "mailer" },
  );
  const [long] = Object.values(
    newNames(
      ["a-service-with-a-name"],
      ["a-service-with-a-name"],
      "customer-portal",
      {},
    ),
  );
  assert.equal(long, "a-service-with-a-name-2");
});

test("they go to the chosen environment, else the one called the same", () => {
  const from = env("staging", "staging");
  const all = [
    env("production", "production"),
    env("test", "staging"),
    env("staging", "staging"),
  ];
  const to = (chosen?: string, places = all) =>
    placesFor(places, from, chosen).there?.environment.name;
  assert.equal(to("test"), "test");
  assert.equal(to(), "staging");
  assert.equal(to("production"), "staging");
  assert.equal(to(undefined, all.slice(0, 2)), "test");
  assert.equal(to(undefined, all.slice(0, 1)), undefined);
});

test("archived services and shared databases hold their names too", () => {
  const service = (name: string) => ({ service: { name } });
  const there = env("production", "production", {
    services: [service("web")],
    archived: [service("old")],
    databases: [{ name: "db" }],
  });
  assert.deepEqual(takenIn(there), ["web", "old", "db"]);
});

test("the command says what the dialog does", () => {
  const from = { project: "tickets", environment: "production" };
  assert.equal(
    moveCli(
      from,
      { project: "club", environment: "production" },
      { web: "tickets-web", db: undefined, mailer: "mailer" },
      true,
    ),
    "dock service move web db mailer -p tickets -e production --to club/production --rename web=tickets-web --rename db=<name> --break",
  );
  assert.match(moveCli(from, {}, { web: "web" }, false), /--to <project>\/pro/);
});

test("the button says what breaks", () => {
  const broken = (service: string) => ({ service, uses: "db", variables: [] });
  assert.equal(moveLabel(2, []), "Move 2");
  assert.equal(
    moveLabel(2, [broken("web"), broken("web"), broken("shared")]),
    "Move 2, web breaks",
  );
  assert.equal(
    moveLabel(1, [broken("shared")]),
    "Move 1, shared variables break",
  );
});
