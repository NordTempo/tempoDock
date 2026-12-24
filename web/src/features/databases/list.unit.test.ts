import assert from "node:assert/strict";
import { test } from "node:test";
import {
  backupFailed,
  type DatabaseConnection,
  dataToShare,
  environmentsOf,
  freeVariable,
  matches,
  type OrgDatabase,
  sharedFor,
  typeOf,
} from "./list.ts";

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

test("a backup that left a database out counts as failed", () => {
  const backup = { status: "succeeded" } as OrgDatabase["backup"];
  assert.ok(!backupFailed(database({ backup })));
  assert.ok(
    backupFailed(
      database({
        backup: { ...backup, error: "docs is not in it" } as typeof backup,
      }),
    ),
  );
});

test("an environment connects to its namesake, else the only one of its kind", () => {
  const main = (environment: string, kind: OrgDatabase["environment_kind"]) =>
    database({
      project: "main",
      shared: true,
      environment,
      environment_kind: kind,
    });
  const production = main("production", "production");
  const staging = main("staging", "non_production");
  const dev = main("dev", "non_production");
  const pick = (
    list: OrgDatabase[],
    name: string,
    kind: OrgDatabase["environment_kind"],
    preview = false,
  ) =>
    sharedFor([database({}), ...list], {
      name,
      kind,
      ...(preview && { preview: {} as never }),
    }).map((d) => d.environment);
  assert.deepEqual(pick([production, staging], "live", "production"), [
    "production",
  ]);
  assert.deepEqual(pick([production, staging, dev], "dev", "non_production"), [
    "dev",
  ]);
  assert.deepEqual(
    pick([production, staging, dev], "qa", "non_production"),
    [],
  );
  assert.deepEqual(pick([production], "staging", "non_production"), []);
  assert.deepEqual(pick([staging], "pr-7", "non_production", true), []);
});

test("a project can share others' databases, not the ones it has", () => {
  const connection = (c: Partial<DatabaseConnection>) =>
    ({
      environment: "production",
      access: "owner",
      ...c,
    }) as DatabaseConnection;
  const connections = [
    connection({ project: "blog", data: "blog" }),
    connection({ project: "docs", data: "docs" }),
    connection({ project: "docs", data: "blog", access: "read" }),
    connection({ project: "docs", data: "alpha", access: "read" }),
    connection({ project: "stats", data: "alpha", access: "read" }),
  ];
  const to = (project: string) =>
    dataToShare(
      { connections, unused: ["old"] },
      { project, environment: "production" },
    );
  assert.deepEqual(to("docs"), [{ data: "old" }]);
  assert.deepEqual(to("shop"), [
    { data: "blog", owner: "blog" },
    { data: "docs", owner: "docs" },
    { data: "alpha", readers: ["docs", "stats"] },
    { data: "old" },
  ]);
});

test("a second database's variable is named after it", () => {
  assert.equal(freeVariable(["PORT"], "main"), "DATABASE_URL");
  assert.equal(freeVariable(["DATABASE_URL"], "my-app"), "MY_APP_DATABASE_URL");
  assert.equal(
    freeVariable(["DATABASE_URL"], "9lives"),
    "_9LIVES_DATABASE_URL",
  );
  assert.equal(
    freeVariable(["DATABASE_URL", "MAIN_DATABASE_URL"], "main"),
    "MAIN_DATABASE_URL_2",
  );
});
