import assert from "node:assert/strict";
import { test } from "node:test";
import { environmentsOf, matches, type OrgDatabase, typeOf } from "./list.ts";

const database = (d: Partial<OrgDatabase>) =>
  ({
    project: "shop",
    environment: "production",
    environment_kind: "production",
    service: "db",
    engine: "postgres",
    used_by: ["web"],
    ...d,
  }) as OrgDatabase;

test("production comes first, whatever it is called", () => {
  const list = [
    database({ environment: "dev", environment_kind: "non_production" }),
    database({ environment: "live" }),
    database({ environment: "dev", environment_kind: "non_production" }),
  ];
  assert.deepEqual(environmentsOf(list), ["live", "dev"]);
});

test("a database is found by its project, type and users", () => {
  const cache = database({
    service: "cache",
    engine: "redis",
    template: "valkey",
  });
  assert.equal(typeOf(cache), "Valkey");
  assert.equal(typeOf(database({ engine: "mysql" })), "MySQL or MariaDB");
  assert.equal(typeOf(database({ template: "valkey" })), "Postgres");
  for (const text of ["SHOP", "valkey", " web "])
    assert.ok(matches(cache, text), text);
  assert.ok(!matches(cache, "postgres"));
});
